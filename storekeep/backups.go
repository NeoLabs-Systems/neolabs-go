package storekeep

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Backups keeps the Keep newest entries of Dir that Match accepts, files or
// folders alike; older ones are removed.
type Backups struct {
	Dir   string
	Match func(name string) bool
	Keep  int
}

// KeepNewest removes all but the keep newest entries of dir that match, by
// modification time and then name, and returns how many it removed. A missing
// dir is not an error.
func KeepNewest(dir string, match func(name string) bool, keep int) (int, error) {
	if keep < 1 || match == nil {
		return 0, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	type entry struct {
		name string
		mod  time.Time
	}
	var list []entry
	for _, e := range entries {
		if !match(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		list = append(list, entry{e.Name(), info.ModTime()})
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].mod.Equal(list[j].mod) {
			return list[i].mod.After(list[j].mod)
		}
		return list[i].name > list[j].name
	})
	removed := 0
	for _, stale := range list[min(keep, len(list)):] {
		if err := os.RemoveAll(filepath.Join(dir, stale.name)); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}
