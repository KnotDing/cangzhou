package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"time"
)

const maxRetentionCount = 100000
const maxRetentionDays = 36500

var snapshotManifestID = regexp.MustCompile(`^[a-f0-9]{32}$`)

func parseRetention(count, days string) (int, int, error) {
	parse := func(s string, max int) (int, error) {
		if s == "" {
			return 0, nil
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n > max {
			return 0, errors.New("快照数量或保留天数无效")
		}
		return n, nil
	}
	c, err := parse(count, maxRetentionCount)
	if err != nil {
		return 0, 0, err
	}
	d, err := parse(days, maxRetentionDays)
	return c, d, err
}

// applyRetention runs while the backup holds the application-wide repository lock.
// Only snapshots marked with this task ID and exact source are candidates.
func (a *App) applyRetention(cfg Config, source, createdID string) error {
	if cfg.RetentionCount == 0 && cfg.RetentionDays == 0 {
		return nil
	}
	if cfg.RetentionCount < 0 || cfg.RetentionCount > maxRetentionCount || cfg.RetentionDays < 0 || cfg.RetentionDays > maxRetentionDays || !snapshotManifestID.MatchString(createdID) {
		return errors.New("清理设置或新快照编号无效，未执行清理")
	}
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Minute)
	defer cancel()
	out, err := a.run(ctx, cfg, "snapshot", "list", "--json", "--show-identical", "--tags", "cangzhoujob:"+cfg.ID, "--", source)
	if err != nil {
		return fmt.Errorf("读取快照失败：%w", err)
	}
	var listed []Snapshot
	if err = json.Unmarshal(out, &listed); err != nil {
		return errors.New("快照列表格式无效，未执行清理")
	}
	snaps := make([]Snapshot, 0, len(listed))
	seen := map[string]bool{}
	for _, s := range listed {
		if s.Source.Path != source {
			continue
		}
		if s.IncompleteReason != "" || s.Root.Summary.Failed != 0 || s.Stats.Errors != 0 || s.Stats.Ignored != 0 {
			continue
		}
		if s.Tags["tag:cangzhoujob"] != cfg.ID || !snapshotManifestID.MatchString(s.ID) || s.Start.IsZero() || seen[s.ID] {
			return errors.New("快照标识或时间无效，未执行清理")
		}
		seen[s.ID] = true
		snaps = append(snaps, s)
	}
	if !seen[createdID] {
		return errors.New("未找到刚完成的快照，未执行清理")
	}
	sort.Slice(snaps, func(i, j int) bool {
		if snaps[i].Start.Equal(snaps[j].Start) {
			return snaps[i].ID > snaps[j].ID
		}
		return snaps[i].Start.After(snaps[j].Start)
	})
	cutoff := time.Now().Add(-time.Duration(cfg.RetentionDays) * 24 * time.Hour)
	for i, s := range snaps {
		if s.ID == createdID || len(s.Pins) != 0 {
			continue
		}
		if (cfg.RetentionCount > 0 && i >= cfg.RetentionCount) || (cfg.RetentionDays > 0 && s.Start.Before(cutoff)) {
			if _, err := a.run(ctx, cfg, "snapshot", "delete", "--delete", "--", s.ID); err != nil {
				return fmt.Errorf("删除旧快照失败（可能已清理部分）：%w", err)
			}
		}
	}
	return nil
}
