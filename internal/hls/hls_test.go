package hls

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gohlslib/v2/pkg/playlist"

	"github.com/redcontritio/papaya-down/internal/transport"
)

func TestParseMaster(t *testing.T) {
	txt := `#EXTM3U
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=4500000,CODECS="one,BANDWIDTH=1,two",BANDWIDTH=5000000,RESOLUTION=1920x1080
1080p/index.m3u8
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=2500000,RESOLUTION=1280x720
720p/index.m3u8
`
	vs := ParseMaster(txt, "https://cdn.example/abc/playlist.m3u8")
	if len(vs) != 2 {
		t.Fatalf("variants = %d", len(vs))
	}
	if vs[0].Height != 1080 || vs[0].Width != 1920 || vs[0].AvgBandwidth != 4500000 || vs[0].Bandwidth != 5000000 || vs[1].Bandwidth != 0 {
		t.Fatalf("first variant = %+v", vs[0])
	}
	if vs[0].URL != "https://cdn.example/abc/1080p/index.m3u8" {
		t.Fatalf("url = %q", vs[0].URL)
	}
	if vs[0].Label != "1080p" || vs[1].Label != "720p" {
		t.Fatalf("labels = %q %q", vs[0].Label, vs[1].Label)
	}
}

func TestParsePlaylist(t *testing.T) {
	txt := `#EXTM3U
#EXT-X-MEDIA-SEQUENCE:10
#EXT-X-MAP:URI="init.mp4"
#EXT-X-KEY:METHOD=AES-128,URI="key.bin",IV=0x0102
#EXTINF:4.0,
seg0.ts
#EXTINF:4.0,
seg1.ts
`
	p := ParsePlaylist(txt, "https://cdn.example/v/playlist.m3u8")
	if p.Init != "https://cdn.example/v/init.mp4" {
		t.Fatalf("init = %q", p.Init)
	}
	if len(p.Segments) != 2 {
		t.Fatalf("segments = %d", len(p.Segments))
	}
	if p.Segments[0].Seq != 10 || p.Segments[1].Seq != 11 {
		t.Fatalf("seq = %d, %d", p.Segments[0].Seq, p.Segments[1].Seq)
	}
	if p.FirstKey == nil || p.FirstKey.Method != "AES-128" {
		t.Fatalf("key = %+v", p.FirstKey)
	}
	if p.FirstKey.URI != "https://cdn.example/v/key.bin" {
		t.Fatalf("key uri = %q", p.FirstKey.URI)
	}
	if len(p.FirstKey.IV) != 16 || p.FirstKey.IV[15] != 0x02 || p.FirstKey.IV[14] != 0x01 {
		t.Fatalf("iv = %x", p.FirstKey.IV)
	}
}

func TestDecryptAES128(t *testing.T) {
	key := bytes.Repeat([]byte{0x11}, 16)
	iv := IVFromSeq(42)
	plain := []byte("hello hls, this is a padded test payload")
	padded := pkcs7Pad(plain, 16)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	blob := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(blob, padded)

	got, err := DecryptAES128(blob, key, iv)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("decrypt = %q, want %q", got, plain)
	}
	if _, err := DecryptAES128(blob, []byte{1, 2}, iv); err == nil {
		t.Fatalf("expected key length error")
	}
}

func TestResolve(t *testing.T) {
	got := Resolve("https://cdn.example/a/b/index.m3u8", "../c/seg.ts")
	if got != "https://cdn.example/a/c/seg.ts" {
		t.Fatalf("resolve = %q", got)
	}
}

func pkcs7Pad(b []byte, size int) []byte {
	n := size - len(b)%size
	return append(append([]byte(nil), b...), bytes.Repeat([]byte{byte(n)}, n)...)
}

func TestParsePlaylistValidation(t *testing.T) {
	for _, tc := range []struct{ tag, want string }{
		{"#EXT-X-BYTERANGE:5@0", "BYTERANGE"},
		{`#EXT-X-MAP:URI="init",BYTERANGE="5@0"`, "BYTERANGE"},
		{`#EXT-X-KEY:METHOD=SAMPLE-AES,URI="key"`, "SAMPLE-AES"},
		{`#EXT-X-KEY:METHOD=AES-128,URI=""`, "URI"},
		{`#EXT-X-KEY:METHOD=AES-128,URI="key",IV=0x0g`, "IV"},
		{`#EXT-X-KEY:METHOD=AES-128,URI="key",IV=0x`, "IV"},
		{`#EXT-X-KEY:METHOD=AES-128,URI="key",IV=0x123456789012345678901234567890123`, "IV"},
	} {
		pl := ParsePlaylist("#EXTM3U\n"+tc.tag+"\n#EXTINF:1,\nseg.ts", "https://cdn.example/list")
		if pl.Err == nil || !strings.Contains(pl.Err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want %q", tc.tag, pl.Err, tc.want)
		}
	}
	pl := ParsePlaylist("#EXTINF:1,\nseg.ts\n#EXT-X-KEY:METHOD=NONE\n#EXTINF:1,\nnext.ts", "https://cdn.example/list")
	if pl.Err != nil || len(pl.Segments) != 2 || pl.Segments[1].Key != nil {
		t.Fatalf("playlist = %+v", pl)
	}
}

type playlistGetter map[string]string

func (g playlistGetter) Get(_ context.Context, url string, _ transport.Request) ([]byte, error) {
	return []byte(g[url]), nil
}

func TestListVariantsRejectsHTML(t *testing.T) {
	const master = "https://cdn.example/master"
	const variant = "https://cdn.example/variant"
	const html = "<html>\n<body>Access denied</body>\n</html>"
	g := playlistGetter{master: html, variant: html}
	if _, err := ListVariants(context.Background(), g, master, ""); err == nil {
		t.Fatal("accepted an HTML master")
	}
	g[master] = "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=100\nvariant"
	info, err := ListVariants(context.Background(), g, master, "")
	if err != nil || len(info.Variants) != 1 || info.Variants[0].Error == "" || info.Variants[0].Segments != 0 {
		t.Fatalf("ListVariants() = %+v, %v", info, err)
	}
}

func TestDecryptRejectsInvalidPadding(t *testing.T) {
	key, iv := make([]byte, aes.BlockSize), make([]byte, aes.BlockSize)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, tail := range [][]byte{nil, {0}, {17}, {1, 2}} {
		var blob []byte
		if tail != nil {
			blob = make([]byte, aes.BlockSize)
			copy(blob[len(blob)-len(tail):], tail)
			cipher.NewCBCEncrypter(block, iv).CryptBlocks(blob, blob)
		}
		if got, err := DecryptAES128(blob, key, iv); err == nil || got != nil {
			t.Errorf("tail %v: decrypt = %x, %v", tail, got, err)
		}
	}
}

func TestFetchRedirectedPlaylists(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/master", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/masters/master.m3u8", http.StatusFound)
	})
	mux.HandleFunc("/masters/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=100,RESOLUTION=1920x1080\nvideo.m3u8\n"))
	})
	mux.HandleFunc("/masters/video.m3u8", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/media/playlist.m3u8", http.StatusFound)
	})
	mux.HandleFunc("/media/playlist.m3u8", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n#EXTINF:1,\nseg.m4s\n"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	info, err := ListVariants(ctx, client, srv.URL+"/master", "")
	if err != nil || len(info.Variants) != 1 || info.Variants[0].Segments != 1 || info.Variants[0].URL != srv.URL+"/masters/video.m3u8" {
		t.Fatalf("ListVariants = %+v, %v", info, err)
	}
	pl, err := FetchPlaylist(ctx, client, transport.Request{URL: info.Variants[0].URL})
	if err != nil || pl.Init != srv.URL+"/media/init.mp4" || len(pl.Segments) != 1 ||
		pl.Segments[0].URL != srv.URL+"/media/seg.m4s" || pl.Segments[0].Key == nil || pl.Segments[0].Key.URI != srv.URL+"/media/key.bin" {
		t.Fatalf("FetchPlaylist = %+v, %v", pl, err)
	}
}

func TestParseMultipleMaps(t *testing.T) {
	const base = "https://cdn.example/streams/list.m3u8"
	for _, tc := range []struct {
		attrs   string
		wantErr bool
	}{
		{`URI="./init.mp4"`, false},
		{`URI="second.mp4"`, true},
		{`URI="init.mp4",BYTERANGE="10@0"`, true},
	} {
		t.Run(tc.attrs, func(t *testing.T) {
			pl := ParseMediaPlaylist("#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:1,\nfirst.m4s\n#EXT-X-MAP:"+tc.attrs+"\n#EXTINF:1,\nsecond.m4s\n", base)
			if tc.wantErr {
				if pl.Err == nil || !strings.Contains(pl.Err.Error(), "EXT-X-MAP") {
					t.Fatalf("expected map error, got %v", pl.Err)
				}
			} else if pl.Err != nil || len(pl.Segments) != 2 || pl.Init != "https://cdn.example/streams/init.mp4" {
				t.Fatalf("playlist = %+v", pl)
			}
		})
	}
}

func TestListVariantsSingleUseRedirect(t *testing.T) {
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/stable", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/media/one-use.m3u8", http.StatusFound)
	})
	mux.HandleFunc("/media/one-use.m3u8", func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) > 1 {
			w.WriteHeader(http.StatusGone)
			return
		}
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n#EXTINF:2,\nseg.ts\n"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	stableURL := srv.URL + "/stable"
	info, err := ListVariants(context.Background(), client, stableURL, "")
	if err != nil || len(info.Variants) != 1 {
		t.Fatalf("ListVariants = %+v, %v", info, err)
	}
	v := info.Variants[0]
	if !v.ProbeOK || !v.Encrypted || v.Segments != 1 || v.Duration != 2 || v.URL != stableURL || hits.Load() != 1 {
		t.Fatalf("variant = %+v, redirected requests = %d", v, hits.Load())
	}
}

func TestMarshalLivePlaylists(t *testing.T) {
	for _, tc := range []struct {
		name, initURI, extension string
		version                  int
	}{
		{"TS", "", ".ts", 3},
		{"fMP4", "init.mp4", ".m4s", 7},
	} {
		for _, mode := range []struct {
			name    string
			kind    playlist.MediaPlaylistType
			endlist bool
		}{
			{"running", playlist.MediaPlaylistTypeEvent, false},
			{"ended", playlist.MediaPlaylistTypeEvent, true},
			{"vod", playlist.MediaPlaylistTypeVOD, true},
		} {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				segments := []LiveSegment{
					{URI: "first" + tc.extension, Duration: 1.25},
					{URI: "second" + tc.extension, Duration: 2.5, Discontinuity: true},
				}
				var data []byte
				var err error
				if mode.kind == playlist.MediaPlaylistTypeVOD {
					data, err = MarshalVODPlaylist(segments, tc.initURI)
				} else {
					data, err = MarshalEventPlaylist(segments, tc.initURI, mode.endlist)
				}
				if err != nil {
					t.Fatal(err)
				}
				var media playlist.Media
				if err := media.Unmarshal(data); err != nil {
					t.Fatal(err)
				}
				if media.Version != tc.version || media.TargetDuration != 3 || media.Endlist != mode.endlist ||
					media.PlaylistType == nil || *media.PlaylistType != mode.kind {
					t.Fatalf("playlist metadata = %+v", media)
				}
				if tc.initURI == "" && media.Map != nil || tc.initURI != "" && (media.Map == nil || media.Map.URI != tc.initURI) {
					t.Fatalf("map = %+v", media.Map)
				}
				if len(media.Segments) != len(segments) {
					t.Fatalf("segment count = %d", len(media.Segments))
				}
				for i, segment := range media.Segments {
					if segment.URI != segments[i].URI || segment.Duration.Seconds() != segments[i].Duration ||
						segment.Discontinuity != segments[i].Discontinuity {
						t.Errorf("segment %d = %+v", i, segment)
					}
				}
			})
		}
	}
}

func TestParseKeyAtSegmentURI(t *testing.T) {
	const base = "https://cdn.example/"
	p := ParsePlaylist(`#EXTM3U
#EXT-X-TARGETDURATION:1
#EXTINF:1,
#EXT-X-KEY:METHOD=AES-128,URI="first.key"
first.ts
#EXTINF:1,
#EXT-X-KEY:METHOD=AES-128,URI="second.key",IV=0x02
second.ts
#EXTINF:1,
third.ts
#EXTINF:1,
#EXT-X-KEY:METHOD=NONE
fourth.ts
#EXTINF:1,
fifth.ts
`, base+"playlist.m3u8")
	if p.Err != nil || len(p.Segments) != 5 {
		t.Fatalf("playlist = %+v", p)
	}
	for i, want := range []string{"first.key", "second.key", "second.key", "", ""} {
		key := p.Segments[i].Key
		if want == "" {
			if key != nil {
				t.Errorf("segment %d unexpectedly encrypted: %+v", i, key)
			}
		} else if key == nil || key.URI != base+want {
			t.Errorf("segment %d key = %+v, want %s", i, key, want)
		}
	}
	if p.FirstKey == nil || p.FirstKey.URI != base+"first.key" {
		t.Errorf("first key = %+v", p.FirstKey)
	}
}

func TestParseWideMediaSequence(t *testing.T) {
	for _, sequence := range []string{"2147483648", "18446744073709551614"} {
		t.Run(sequence, func(t *testing.T) {
			p := ParsePlaylist("#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:"+sequence+
				"\n#EXT-X-KEY:METHOD=AES-128,URI=\"key\"\n#EXTINF:1,\na.ts\n#EXTINF:1,\nb.ts\n", "https://cdn.example/list.m3u8")
			if p.Err != nil || len(p.Segments) != 2 {
				t.Fatalf("playlist = %+v", p)
			}
			want := uint64(2147483648)
			if sequence == "18446744073709551614" {
				want = 18446744073709551614
			}
			for i, segment := range p.Segments {
				iv := IVFromSeq(segment.Seq)
				if segment.Seq != want+uint64(i) || !bytes.Equal(iv[:8], make([]byte, 8)) ||
					binary.BigEndian.Uint64(iv[8:]) != want+uint64(i) || segment.Key == nil || segment.Key.IV != nil {
					t.Errorf("segment %d = %+v, implicit IV = %x", i, segment, iv)
				}
			}
		})
	}
}

func TestParseDiscontinuity(t *testing.T) {
	p := ParsePlaylist("#EXTM3U\n#EXTINF:1,\na.ts\n#EXTINF:1,\n#EXT-X-DISCONTINUITY\nb.ts\n#EXTINF:1,\nc.ts\n", "")
	if p.Err != nil || len(p.Segments) != 3 {
		t.Fatalf("playlist = %+v", p)
	}
	for i, segment := range p.Segments {
		if segment.Discontinuity != (i == 1) {
			t.Errorf("segment %d discontinuity = %t", i, segment.Discontinuity)
		}
	}
}

func TestParsePlaylistGap(t *testing.T) {
	const base = "https://cdn.example/"
	pl := ParsePlaylist("#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXTINF:1,\nfirst.ts\n#EXTINF:1,\n#EXT-X-GAP\nmissing-404.ts\n#EXTINF:1,\nlast.ts\n#EXT-X-ENDLIST\n", base)
	if pl.Err != nil || len(pl.Segments) != 3 {
		t.Fatalf("playlist = %+v", pl)
	}
	if first, gap, last := pl.Segments[0], pl.Segments[1], pl.Segments[2]; first.Gap || !gap.Gap || last.Gap ||
		gap.URL != base+"missing-404.ts" || gap.Seq != first.Seq+1 || last.Seq != gap.Seq+1 {
		t.Fatalf("segments = %+v", pl.Segments)
	}
}
