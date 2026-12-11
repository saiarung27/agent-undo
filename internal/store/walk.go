package store

import (
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

type walkItem struct {
	rel  string // slash-separated, relative to root
	info fs.FileInfo
	err  error // set when the entry (or the folder's listing) can't be read
}

// walkParallel lists everything under root without following symlinks,
// reading several folders at once. skip is called for every path; a
// skipped folder is not entered. It stops early with ErrTooBig past
// maxItems entries. Order of the result is unspecified.
func walkParallel(root string, skip func(rel string, isDir bool) bool, workers, maxItems int) ([]walkItem, error) {
	if _, err := os.Lstat(root); err != nil {
		return nil, err
	}
	var (
		mu    sync.Mutex
		items []walkItem
		wg    sync.WaitGroup
		count atomic.Int64
		big   atomic.Bool
		sem   = make(chan struct{}, workers)
	)
	var visit func(rel string)
	visit = func(rel string) {
		defer wg.Done()
		if big.Load() {
			return
		}
		sem <- struct{}{}
		dir := root
		if rel != "" {
			dir = filepath.Join(root, filepath.FromSlash(rel))
		}
		des, err := os.ReadDir(dir)
		var local []walkItem
		var subdirs []string
		if err != nil && rel != "" {
			if !os.IsNotExist(err) {
				local = append(local, walkItem{rel: rel, err: err})
			}
		}
		for _, d := range des {
			r := d.Name()
			if rel != "" {
				r = rel + "/" + d.Name()
			}
			isDir := d.IsDir()
			if skip(r, isDir) {
				continue
			}
			info, err := d.Info()
			if err != nil {
				if os.IsNotExist(err) {
					continue // removed while we were listing
				}
				local = append(local, walkItem{rel: r, err: err})
				continue
			}
			local = append(local, walkItem{rel: r, info: info})
			if isDir {
				subdirs = append(subdirs, r)
			}
		}
		<-sem
		if count.Add(int64(len(local))) > int64(maxItems) {
			big.Store(true)
			return
		}
		mu.Lock()
		items = append(items, local...)
		mu.Unlock()
		for _, sd := range subdirs {
			wg.Add(1)
			go visit(sd)
		}
	}
	wg.Add(1)
	visit("")
	wg.Wait()
	if big.Load() {
		return nil, ErrTooBig
	}
	return items, nil
}
