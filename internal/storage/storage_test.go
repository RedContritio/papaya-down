package storage

import (
	"context"
	"testing"
)

func TestLocalSinkDeliver(t *testing.T) {
	var sink Sink = LocalSink{}
	if sink.Name() != "local" {
		t.Fatalf("Name() = %q, want local", sink.Name())
	}
	b := Bundle{
		OutDir:    "/tmp/out",
		Folder:    "/tmp/out/demo",
		File:      "/tmp/out/demo/demo.mp4",
		MetaFiles: []string{"poster.jpg", "demo.nfo"},
		Size:      1024,
	}
	res, err := sink.Deliver(context.Background(), b, nil)
	if err != nil {
		t.Fatalf("Deliver failed: %v", err)
	}
	if !res.Local || res.Location != b.File || res.File != b.File || res.Folder != b.Folder || res.Size != b.Size {
		t.Fatalf("unexpected DeliverResult: %+v", res)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := sink.Deliver(ctx, b, nil); err == nil {
		t.Fatal("expected error for canceled context")
	}
}
