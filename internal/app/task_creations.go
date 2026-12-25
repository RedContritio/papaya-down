package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sync"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/task"
)

const (
	taskCreationTTL    = 30 * time.Minute
	maxTaskCreations   = 256
	maxCreationEntries = 4096
)

type taskCreations struct {
	mu  sync.Mutex
	ops map[string]*taskCreation
}

type taskCreation struct {
	fingerprint [sha256.Size]byte
	turn        chan struct{}
	users       int
	expires     time.Time
	entries     map[taskEntryKey]createdTask
	series      map[int]seriesInfo
}

type taskEntryKey struct {
	url     int
	episode int
	stream  string
}
type createdTask struct {
	id        string
	title     string
	url       string
	streamID  string
	streamKey string
}
type seriesInfo struct {
	title    string
	provider string
	episodes []string
}

func (t createdTask) response() map[string]string {
	m := map[string]string{"id": t.id, "title": t.title, "url": t.url}
	if t.streamID != "" {
		m["stream_id"] = t.streamID
	}
	if t.streamKey != "" {
		m["stream_key"] = t.streamKey
	}
	return m
}

func (op *taskCreation) record(key taskEntryKey, t *task.Task, url, streamID, streamKey string) map[string]string {
	entry := createdTask{id: t.ID, title: t.Title, url: url, streamID: streamID, streamKey: streamKey}
	if op.entries != nil {
		op.entries[key] = entry
	}
	return entry.response()
}

func (c *taskCreations) acquire(ctx context.Context, req CreateTasksReq, itemCount int) (*taskCreation, func(), error) {
	if req.ClientRequestID == "" {
		return &taskCreation{series: make(map[int]seriesInfo)}, func() {}, nil
	}
	if itemCount < 1 {
		itemCount = 1
	}
	if len(req.ClientRequestID) > 256 || itemCount > maxCreationEntries {
		return nil, nil, apperr.New(apperr.CodeInvalidInput, "任务请求超出上限")
	}
	data, err := json.Marshal(req)
	if err != nil {
		return nil, nil, err
	}
	fingerprint := sha256.Sum256(data)
	c.mu.Lock()
	now := time.Now()
	var oldest string
	for id, op := range c.ops {
		if op.users != 0 {
			continue
		}
		if !op.expires.After(now) {
			delete(c.ops, id)
		} else if oldest == "" || op.expires.Before(c.ops[oldest].expires) {
			oldest = id
		}
	}
	op := c.ops[req.ClientRequestID]
	if op == nil {
		if len(c.ops) >= maxTaskCreations {
			if oldest == "" {
				c.mu.Unlock()
				return nil, nil, apperr.New(apperr.CodeConflict, "任务创建请求过多，请稍后重试")
			}
			delete(c.ops, oldest)
		}
		if c.ops == nil {
			c.ops = make(map[string]*taskCreation)
		}
		op = &taskCreation{
			fingerprint: fingerprint,
			turn:        make(chan struct{}, 1),
			entries:     make(map[taskEntryKey]createdTask),
			series:      make(map[int]seriesInfo),
		}
		c.ops[req.ClientRequestID] = op
	} else if op.fingerprint != fingerprint {
		c.mu.Unlock()
		return nil, nil, apperr.New(apperr.CodeConflict, "任务请求编号已用于其他请求")
	}
	op.users++
	c.mu.Unlock()

	releaseUser := func() {
		c.mu.Lock()
		op.users--
		op.expires = time.Now().Add(taskCreationTTL)
		c.mu.Unlock()
	}
	select {
	case op.turn <- struct{}{}:
		return op, func() {
			<-op.turn
			releaseUser()
		}, nil
	case <-ctx.Done():
		releaseUser()
		return nil, nil, ctx.Err()
	}
}
