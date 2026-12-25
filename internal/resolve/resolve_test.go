package resolve

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
)

type fakeResolver struct {
	id    string
	score int
	fn    func(ctx context.Context, in Input) (Media, error)
}

func (f fakeResolver) ID() string       { return f.id }
func (f fakeResolver) Name() string     { return f.id }
func (f fakeResolver) Score(string) int { return f.score }
func (f fakeResolver) Resolve(ctx context.Context, in Input) (Media, error) {
	return f.fn(ctx, in)
}

func TestHintFirstAndFallback(t *testing.T) {
	order := make([]string, 0, 2)
	alpha := fakeResolver{id: "alpha", score: 50, fn: func(ctx context.Context, in Input) (Media, error) {
		order = append(order, "alpha")
		return Media{}, ErrNotMine
	}}
	beta := fakeResolver{id: "beta", score: 10, fn: func(ctx context.Context, in Input) (Media, error) {
		order = append(order, "beta")
		return Media{Title: "ok"}, nil
	}}
	reg := NewRegistry([]Resolver{beta, alpha})
	media, err := reg.Resolve(context.Background(), "https://x/1", "", nil)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if media.Title != "ok" || media.Provider != "beta" {
		t.Fatalf("media = %+v", media)
	}
	if len(order) != 2 || order[0] != "alpha" || order[1] != "beta" {
		t.Fatalf("order = %v", order)
	}
}

func TestHintOverridesScore(t *testing.T) {
	order := make([]string, 0, 2)
	low := fakeResolver{id: "low", score: 1, fn: func(ctx context.Context, in Input) (Media, error) {
		order = append(order, "low")
		return Media{Title: "low"}, nil
	}}
	high := fakeResolver{id: "high", score: 90, fn: func(ctx context.Context, in Input) (Media, error) {
		order = append(order, "high")
		return Media{Title: "high"}, nil
	}}
	reg := NewRegistry([]Resolver{high, low})
	media, err := reg.Resolve(context.Background(), "https://x/1", "low", nil)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if media.Title != "low" || len(order) != 1 {
		t.Fatalf("hint should win: media=%+v order=%v", media, order)
	}
}

func TestSharedFetch(t *testing.T) {
	var calls int32
	fetch := func(ctx context.Context, url string) (Page, error) {
		atomic.AddInt32(&calls, 1)
		return Page{URL: url, Body: []byte("page")}, nil
	}
	a := fakeResolver{id: "a", score: 10, fn: func(ctx context.Context, in Input) (Media, error) {
		if _, err := in.Fetch(ctx, "https://x/page"); err != nil {
			return Media{}, err
		}
		return Media{}, ErrNotMine
	}}
	b := fakeResolver{id: "b", score: 5, fn: func(ctx context.Context, in Input) (Media, error) {
		if _, err := in.Fetch(ctx, "https://x/page"); err != nil {
			return Media{}, err
		}
		return Media{Title: "ok"}, nil
	}}
	reg := NewRegistry([]Resolver{a, b})
	if _, err := reg.Resolve(context.Background(), "https://x/1", "", fetch); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if calls != 1 {
		t.Fatalf("fetch calls = %d, want 1", calls)
	}
}

func TestMaxAttempts(t *testing.T) {
	var calls int
	resolver := func(i int) Resolver {
		return fakeResolver{id: fmt.Sprintf("r%d", i), score: 10 - i, fn: func(ctx context.Context, in Input) (Media, error) {
			calls++
			return Media{}, errors.New("network")
		}}
	}
	reg := NewRegistry([]Resolver{resolver(0), resolver(1), resolver(2), resolver(3)})
	_, err := reg.Resolve(context.Background(), "https://x/1", "", nil)
	if err == nil {
		t.Fatalf("expected error")
	}
	var ae *Error
	if !errors.As(err, &ae) {
		t.Fatalf("error type = %T", err)
	}
	if len(ae.Attempts) != MaxAttempts || calls != MaxAttempts {
		t.Fatalf("attempts = %d, calls = %d", len(ae.Attempts), calls)
	}
}

func TestAllNotMine(t *testing.T) {
	reg := NewRegistry([]Resolver{fakeResolver{id: "a", score: 10, fn: func(context.Context, Input) (Media, error) {
		return Media{}, ErrNotMine
	}}})
	_, err := reg.Resolve(context.Background(), "https://x/1", "", nil)
	if err == nil {
		t.Fatalf("expected error")
	}
	var ae *Error
	if !errors.As(err, &ae) || len(ae.Attempts) != 0 {
		t.Fatalf("not-mine should not count as attempt: %+v", ae)
	}
}

func TestTerminalStopsFallback(t *testing.T) {
	var calledFallback bool
	reg := NewRegistry([]Resolver{
		fakeResolver{id: "site", score: 60, fn: func(context.Context, Input) (Media, error) {
			return Media{}, fmt.Errorf("全部被过滤: %w", ErrTerminal)
		}},
		fakeResolver{id: "sniffer", score: 1, fn: func(context.Context, Input) (Media, error) {
			calledFallback = true
			return Media{Title: "sniffer"}, nil
		}},
	})
	_, err := reg.Resolve(context.Background(), "https://site.test/1", "", nil)
	if !IsTerminal(err) {
		t.Fatalf("expected ErrTerminal, got %v", err)
	}
	if calledFallback {
		t.Fatal("fallback resolver ran after ErrTerminal")
	}
}

func TestComputeStreamKeyPurityAndQueryOrder(t *testing.T) {
	k1 := ComputeStreamKey("HTTPS://CDN.Example:443/v/master.m3u8?b=2&a=1", nil)
	k2 := ComputeStreamKey("https://cdn.example/v/master.m3u8?a=1&b=2", nil)
	if k1 != k2 || len(k1) != 16 {
		t.Fatalf("canonical keys differ: %q vs %q", k1, k2)
	}
	// Preserve repeated-param value order
	ordA := ComputeStreamKey("https://cdn.example/v.m3u8?id=A&id=B", nil)
	ordB := ComputeStreamKey("https://cdn.example/v.m3u8?id=B&id=A", nil)
	if ordA == ordB {
		t.Fatal("repeated query param value order was lost")
	}
	// Explicit ignore_query_params strips only configured keys
	sig1 := ComputeStreamKey("https://cdn.example/v.m3u8?id=1&token=aaa&exp=100", []string{"token", "exp"})
	sig2 := ComputeStreamKey("https://cdn.example/v.m3u8?id=1&token=bbb&exp=200", []string{"token", "exp"})
	if sig1 != sig2 {
		t.Fatalf("ignored query params did not match: %q vs %q", sig1, sig2)
	}
	if sig1 == ComputeStreamKey("https://cdn.example/v.m3u8?id=2&token=aaa", []string{"token", "exp"}) {
		t.Fatal("non-ignored param collision")
	}
}
