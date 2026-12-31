package ui

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cicadaclock/umango/internal/racesim"
	"github.com/fsnotify/fsnotify"
)

// watchCareerSnapshot reloads the active career file after each write and passes each parsed
// snapshot to deliver. If the career folder does not exist or watching fails, it logs and returns
// cleanly.
func watchCareerSnapshot(path string, deliver func(racesim.CareerSnapshot)) {
	if path == "" {
		return
	}
	dir := filepath.Dir(path)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		log.Printf("watch career snapshot: %s unavailable", dir)
		return
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		log.Printf("watch career snapshot: %v", err)
		return
	}
	defer watcher.Close()
	if err := watcher.Add(dir); err != nil {
		log.Printf("watch %s: %v", dir, err)
		return
	}

	target := filepath.Base(path)
	settle := time.NewTimer(resultsSettleDelay)
	settle.Stop()
	for {
		select {
		case event, ok := <-watcher.Events:
			if !ok {
				return
			}
			if event.Op != fsnotify.Chmod && strings.EqualFold(filepath.Base(event.Name), target) {
				settle.Reset(resultsSettleDelay)
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return
			}
			log.Printf("watch %s: %v", dir, err)
		case <-settle.C:
			snap, err := racesim.LoadCareerSnapshot(path)
			if err != nil {
				log.Printf("reload career snapshot from %s: %v", path, err)
				continue
			}
			deliver(snap)
		}
	}
}
