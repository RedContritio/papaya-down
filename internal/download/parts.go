package download

import (
	"context"
	"path/filepath"
	"sync"

	"github.com/redcontritio/papaya-down/internal/hls"
	"github.com/redcontritio/papaya-down/internal/transport"
)

var partsRuns = struct {
	sync.Mutex
	runs map[string]*partsRun
}{runs: make(map[string]*partsRun)}

type partsRun struct {
	dir  string
	done chan struct{}
}

func acquireParts(ctx context.Context, dir string) (*partsRun, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for ctx.Err() == nil {
		partsRuns.Lock()
		previous := partsRuns.runs[dir]
		if previous == nil || previous.done == nil {
			run := &partsRun{dir: dir, done: make(chan struct{})}
			partsRuns.runs[dir] = run
			partsRuns.Unlock()
			return run, nil
		}
		done := previous.done
		partsRuns.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	return nil, ctx.Err()
}

func (r *partsRun) release(retain bool) {
	partsRuns.Lock()
	defer partsRuns.Unlock()
	if r.done == nil {
		return
	}
	if !retain {
		delete(partsRuns.runs, r.dir)
	}
	close(r.done)
	r.done = nil
}

func (r *partsRun) cleanup(remove func()) {
	partsRuns.Lock()
	defer partsRuns.Unlock()
	if partsRuns.runs[r.dir] == r {
		remove()
		delete(partsRuns.runs, r.dir)
	}
}

func fetchPlaylist(ctx context.Context, client Client, req transport.Request) (hls.Playlist, error) {
	var text, finalURL string
	var err error
	if getter, ok := client.(interface {
		GetTextWithURL(context.Context, transport.Request) (string, string, error)
	}); ok {
		text, finalURL, err = getter.GetTextWithURL(ctx, req)
	} else {
		var body []byte
		body, err = client.Get(ctx, req.URL, req)
		text, finalURL = string(body), req.URL
	}
	if err != nil {
		return hls.Playlist{}, err
	}
	pl := hls.ParsePlaylist(text, finalURL)
	return pl, pl.Err
}
