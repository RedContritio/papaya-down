package app

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/hls"
	"github.com/redcontritio/papaya-down/internal/resolve"
)

const (
	maxResolveSnapshots = 128
	resolveSnapshotTTL  = 15 * time.Minute
	maxConcurrentProbes = 4
)

type resolveSnapshot struct {
	id                string
	media             resolve.Media
	ignoreQueryParams []string
	probed            map[string]StreamProbe
	expires           time.Time
}

type resolveSnapshotStore struct {
	mu    sync.Mutex
	items map[string]*resolveSnapshot
	now   func() time.Time
}

func newResolveSnapshotStore() *resolveSnapshotStore {
	return &resolveSnapshotStore{
		items: make(map[string]*resolveSnapshot, 32),
		now:   time.Now,
	}
}

func (s *resolveSnapshotStore) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *resolveSnapshotStore) Put(media resolve.Media, ignoreQueryParams []string, initialProbes map[string]StreamProbe) string {
	var raw [12]byte
	_, _ = rand.Read(raw[:])
	id := hex.EncodeToString(raw[:])

	now := s.currentTime()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items == nil {
		s.items = make(map[string]*resolveSnapshot, 32)
	}
	var oldestKey string
	var oldestExp time.Time
	for k, v := range s.items {
		if !v.expires.After(now) {
			delete(s.items, k)
			continue
		}
		if oldestKey == "" || v.expires.Before(oldestExp) {
			oldestKey = k
			oldestExp = v.expires
		}
	}
	if len(s.items) >= maxResolveSnapshots && oldestKey != "" {
		delete(s.items, oldestKey)
	}
	probed := make(map[string]StreamProbe, len(initialProbes))
	for k, v := range initialProbes {
		probed[k] = cloneStreamProbe(v)
	}
	s.items[id] = &resolveSnapshot{
		id:                id,
		media:             cloneMedia(media),
		ignoreQueryParams: append([]string(nil), ignoreQueryParams...),
		probed:            probed,
		expires:           now.Add(resolveSnapshotTTL),
	}
	return id
}

func (s *resolveSnapshotStore) Get(id string) (resolve.Media, []string, map[string]StreamProbe, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return resolve.Media{}, nil, nil, apperr.New(apperr.CodeConflict, "缺少解析快照，请刷新后重试")
	}
	now := s.currentTime()
	s.mu.Lock()
	defer s.mu.Unlock()
	snap, ok := s.items[id]
	if !ok || !snap.expires.After(now) {
		delete(s.items, id)
		return resolve.Media{}, nil, nil, apperr.New(apperr.CodeConflict, "解析快照已过期，请刷新页面后重试")
	}
	probed := make(map[string]StreamProbe, len(snap.probed))
	for k, v := range snap.probed {
		probed[k] = cloneStreamProbe(v)
	}
	return cloneMedia(snap.media), append([]string(nil), snap.ignoreQueryParams...), probed, nil
}

func (s *resolveSnapshotStore) Stream(resolveID, streamID string) (resolve.Media, resolve.Stream, []string, *StreamProbe, error) {
	media, ignoreParams, probed, err := s.Get(resolveID)
	if err != nil {
		return resolve.Media{}, resolve.Stream{}, nil, nil, err
	}
	streamID = strings.TrimSpace(streamID)
	if streamID == "" {
		return resolve.Media{}, resolve.Stream{}, nil, nil, apperr.New(apperr.CodeInvalidInput, "缺少流 ID")
	}
	for _, st := range media.Streams {
		if st.ID == streamID {
			var p *StreamProbe
			if v, ok := probed[streamID]; ok {
				cp := cloneStreamProbe(v)
				p = &cp
			}
			return media, st, ignoreParams, p, nil
		}
	}
	return resolve.Media{}, resolve.Stream{}, nil, nil, apperr.New(apperr.CodeInvalidInput, "无效的流 ID: "+streamID)
}

func (s *resolveSnapshotStore) RecordProbe(resolveID, streamID string, probe StreamProbe) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if snap, ok := s.items[resolveID]; ok {
		if snap.probed == nil {
			snap.probed = make(map[string]StreamProbe)
		}
		snap.probed[streamID] = cloneStreamProbe(probe)
	}
}

func cloneStreamProbe(p StreamProbe) StreamProbe {
	cp := p
	if p.Variants != nil {
		cp.Variants = append([]hls.Variant(nil), p.Variants...)
	}
	return cp
}

func cloneMedia(m resolve.Media) resolve.Media {
	cp := m
	if m.Cast != nil {
		cp.Cast = append([]string(nil), m.Cast...)
	}
	if m.Genres != nil {
		cp.Genres = append([]string(nil), m.Genres...)
	}
	if m.Streams != nil {
		cp.Streams = append([]resolve.Stream(nil), m.Streams...)
	}
	if m.Episodes != nil {
		cp.Episodes = append([]resolve.Episode(nil), m.Episodes...)
	}
	if m.Selected != nil {
		sel := *m.Selected
		cp.Selected = &sel
	}
	return cp
}
