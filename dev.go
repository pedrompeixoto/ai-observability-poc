package main

// Dev mode (-dev): live reload for the dashboard.
//
// A goroutine polls the mtimes of everything under web/ and, when something changes, sends a
// "reload" event on /dev/reload (SSE). Every connection also starts with a "hello" event carrying
// this process's boot ID, so a page that reconnects after a Go restart sees a new ID and reloads.
// Off by default: a reload wipes the dashboard's in-memory state (the relay stores nothing), which
// you only want while editing the page. Without -dev, /dev/reload answers 404 and the page's
// EventSource gives up for good.

import (
	"flag"
	"fmt"
	"hash/fnv"
	"io/fs"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	devMode = flag.Bool("dev", false, "dev mode: reload open dashboards when web/ changes or the relay restarts")
	addr    = flag.String("addr", ":4318", "listen address (OTLP endpoint for launched sessions stays :4318)")
)

var (
	reloadMu   sync.Mutex
	reloadSubs = map[chan struct{}]struct{}{}
	bootID     = strconv.FormatInt(time.Now().UnixNano(), 36)
)

// startDev registers /dev/reload and starts watching dir.
func startDev(dir string) {
	http.HandleFunc("/dev/reload", devReloadHandler)
	go watchDir(dir, 300*time.Millisecond)
	log.Println("dev mode: dashboards reload when", dir+"/ changes (SSE: /dev/reload)")
}

func notifyReload() {
	reloadMu.Lock()
	defer reloadMu.Unlock()
	for ch := range reloadSubs {
		select {
		case ch <- struct{}{}:
		default: // a reload is already pending for this client
		}
	}
}

func watchDir(dir string, every time.Duration) {
	prev := dirSignature(dir)
	for range time.Tick(every) {
		if s := dirSignature(dir); s != prev {
			prev = s
			log.Println("dev: web/ changed, reloading dashboards")
			notifyReload()
		}
	}
}

// dirSignature hashes path, size and mtime of every file under dir, so edits, adds and deletes all
// change it. Dotfiles and editor backups (~) are skipped.
func dirSignature(dir string) uint64 {
	h := fnv.New64a()
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if n := d.Name(); strings.HasPrefix(n, ".") || strings.HasSuffix(n, "~") {
			return nil
		}
		if info, err := d.Info(); err == nil {
			fmt.Fprintf(h, "%s|%d|%d\n", p, info.Size(), info.ModTime().UnixNano())
		}
		return nil
	})
	return h.Sum64()
}

func devReloadHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	rc := http.NewResponseController(w)

	ch := make(chan struct{}, 1)
	reloadMu.Lock()
	reloadSubs[ch] = struct{}{}
	reloadMu.Unlock()
	defer func() {
		reloadMu.Lock()
		delete(reloadSubs, ch)
		reloadMu.Unlock()
	}()

	// retry: reconnect fast while the relay restarts; hello: lets the page spot a new process.
	fmt.Fprintf(w, "retry: 500\nevent: hello\ndata: %s\n\n", bootID)
	if err := rc.Flush(); err != nil {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			fmt.Fprint(w, "event: reload\ndata: web\n\n")
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}
