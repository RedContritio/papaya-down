// Package hls 解析 m3u8：主播放列表、清晰度探测、分片列表与 AES-128 解密。
package hls

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"fmt"
	"math"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gohlslib/v2/pkg/playlist"
	"github.com/bluenviron/gohlslib/v2/pkg/playlist/primitives"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/transport"
)

// Getter 是 hls 需要的最小传输能力。
type Getter interface {
	Get(ctx context.Context, rawurl string, req transport.Request) ([]byte, error)
}

type redirectGetter interface {
	GetTextWithURL(context.Context, transport.Request) (string, string, error)
}

func fetchText(ctx context.Context, g Getter, req transport.Request) (string, string, error) {
	if getter, ok := g.(redirectGetter); ok {
		return getter.GetTextWithURL(ctx, req)
	}
	body, err := g.Get(ctx, req.URL, req)
	return string(body), req.URL, err
}

func FetchMaster(ctx context.Context, g Getter, req transport.Request) ([]Variant, string, error) {
	variants, _, finalURL, err := fetchMaster(ctx, g, req)
	return variants, finalURL, err
}

func fetchMaster(ctx context.Context, g Getter, req transport.Request) ([]Variant, Playlist, string, error) {
	txt, finalURL, err := fetchText(ctx, g, req)
	if err != nil {
		return nil, Playlist{}, "", err
	}
	decoded, sequence, err := decodePlaylist(txt)
	if err != nil {
		return nil, Playlist{}, finalURL, err
	}
	if master, ok := decoded.(*playlist.Multivariant); ok {
		return masterVariants(master, finalURL), Playlist{}, finalURL, nil
	}
	return nil, mediaPlaylist(decoded.(*playlist.Media), sequence, txt, finalURL), finalURL, nil
}

func FetchPlaylist(ctx context.Context, g Getter, req transport.Request) (Playlist, error) {
	txt, finalURL, err := fetchText(ctx, g, req)
	if err != nil {
		return Playlist{}, err
	}
	pl := ParsePlaylist(txt, finalURL)
	return pl, pl.Err
}

func SortVariants(variants []Variant) {
	sort.SliceStable(variants, func(i, j int) bool { return variants[i].Height > variants[j].Height })
}

// Variant 是一个清晰度档位及其探测结果。
type Variant struct {
	URL          string  `json:"url"`
	Width        int     `json:"width"`
	Height       int     `json:"height"`
	Bandwidth    int     `json:"bandwidth"`
	AvgBandwidth int     `json:"avg_bandwidth"`
	Label        string  `json:"label"`
	Segments     int     `json:"segments"`
	ProbeOK      bool    `json:"probe_ok"`
	Encrypted    bool    `json:"encrypted"`
	Duration     float64 `json:"duration"`
	SizeEst      int64   `json:"size_est"`
	Error        string  `json:"error,omitempty"`
}

// StreamInfo 是一次清晰度探测的结果。
type StreamInfo struct {
	StreamID string    `json:"stream_id"`
	Master   string    `json:"master"`
	Variants []Variant `json:"variants"`
}

func decodePlaylist(txt string) (playlist.Playlist, uint64, error) {
	txt = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(txt), "\ufeff"))
	line, _ := primitives.ReadLine(txt)
	if line != "#EXTM3U" {
		if !strings.HasPrefix(line, "#") || !strings.Contains("\n"+txt, "\n#EXTINF:") {
			return nil, 0, fmt.Errorf("无效的 HLS 播放列表：缺少 #EXTM3U 或 #EXTINF")
		}
		txt = "#EXTM3U\n" + txt
	}
	const sequenceTag = "#EXT-X-MEDIA-SEQUENCE:"
	var sequence uint64
	var normalized strings.Builder
	for txt != "" {
		var line string
		line, txt = primitives.ReadLine(txt)
		if value, ok := strings.CutPrefix(line, sequenceTag); ok {
			var err error
			sequence, err = strconv.ParseUint(value, 10, 64)
			if err != nil {
				return nil, 0, fmt.Errorf("EXT-X-MEDIA-SEQUENCE：%w", err)
			}
			if sequence > math.MaxInt32 {
				line = sequenceTag + "0"
			}
		}
		normalized.WriteString(line)
		normalized.WriteByte('\n')
	}
	txt = normalized.String()
	decoded, err := playlist.Unmarshal([]byte(txt))
	if err != nil && err.Error() == "TARGETDURATION not set" && !strings.Contains(txt, "\n#EXT-X-TARGETDURATION:") {
		_, rest := primitives.ReadLine(txt)
		decoded, err = playlist.Unmarshal([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:1\n" + rest))
	}
	if err != nil {
		return nil, 0, fmt.Errorf("无效的 HLS 播放列表：%w", err)
	}
	return decoded, sequence, nil
}

// ParseMaster 解析主播放列表。
func ParseMaster(txt, masterURL string) []Variant {
	decoded, _, err := decodePlaylist(txt)
	if err != nil {
		return nil
	}
	master, _ := decoded.(*playlist.Multivariant)
	return masterVariants(master, masterURL)
}

func masterVariants(master *playlist.Multivariant, masterURL string) []Variant {
	if master == nil {
		return nil
	}
	variants := make([]Variant, 0, len(master.Variants))
	for _, stream := range master.Variants {
		v := Variant{URL: Resolve(masterURL, stream.URI), Bandwidth: stream.Bandwidth}
		if w, h, ok := strings.Cut(stream.Resolution, "x"); ok {
			v.Width, _ = strconv.Atoi(w)
			v.Height, _ = strconv.Atoi(h)
		}
		if stream.AverageBandwidth != nil {
			v.AvgBandwidth = *stream.AverageBandwidth
		}
		v.Label = labelOf(v.Height)
		variants = append(variants, v)
	}
	return variants
}

// ListVariants 拉主列表并逐档探测分片数与时长（下载路径默认重试 4 次）。
func ListVariants(ctx context.Context, g Getter, masterURL, referer string) (StreamInfo, error) {
	return listVariants(ctx, g, masterURL, referer, 4)
}

// ProbeVariants 执行轻量单次探测（Tries: 1，避免重试放大），用于详情解析与按需切流探测。
func ProbeVariants(ctx context.Context, g Getter, masterURL, referer string) (StreamInfo, error) {
	return listVariants(ctx, g, masterURL, referer, 1)
}

func listVariants(ctx context.Context, g Getter, masterURL, referer string, tries int) (StreamInfo, error) {
	if tries <= 0 {
		tries = 1
	}
	info := StreamInfo{Master: masterURL}
	variants, media, _, err := fetchMaster(ctx, g, transport.Request{
		URL: masterURL, Referer: referer, Tries: tries, IdleTimeout: 15 * time.Second, Timeout: 30 * time.Second,
	})
	if err != nil {
		return info, err
	}
	if len(variants) == 0 {
		v := playlistVariant(Variant{URL: masterURL}, media)
		info.Variants = []Variant{v}
		if v.Segments == 0 && v.Error == "" {
			info.Variants = info.Variants[:0]
		}
		return info, nil
	}
	const maxVariants = 16
	if len(variants) > maxVariants {
		variants = variants[:maxVariants]
	}

	workers := min(4, len(variants))
	jobs := make(chan int, len(variants))
	for i := range variants {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				variants[i] = probeVariant(ctx, g, variants[i], referer, tries)
			}
		}()
	}
	wg.Wait()

	kept := variants[:0]
	for _, v := range variants {
		if v.Segments > 0 || v.Error != "" {
			kept = append(kept, v)
		}
	}
	SortVariants(kept)
	info.Variants = kept
	return info, nil
}

func probeVariant(ctx context.Context, g Getter, v Variant, referer string, tries int) Variant {
	pl, err := FetchPlaylist(ctx, g, transport.Request{
		URL: v.URL, Referer: referer, Tries: tries, IdleTimeout: 15 * time.Second, Timeout: 30 * time.Second,
	})
	pl.Err = err
	return playlistVariant(v, pl)
}

func playlistVariant(v Variant, pl Playlist) Variant {
	if v.Label == "" {
		v.Label = labelOf(v.Height)
	}
	if pl.Err != nil {
		v.Error = truncate(pl.Err.Error(), 120)
		return v
	}
	v.Segments = len(pl.Segments)
	v.ProbeOK = v.Segments > 0
	v.Encrypted = pl.FirstKey != nil
	v.Duration = pl.duration
	br := v.AvgBandwidth
	if br == 0 {
		br = v.Bandwidth
	}
	if br > 0 && v.Duration > 0 {
		v.SizeEst = int64(float64(br) / 8 * v.Duration)
	}
	return v
}

// Segment 是一个分片；Key 为该段的加密信息。
type Segment struct {
	URL           string  `json:"url"`
	Duration      float64 `json:"duration,omitempty"`
	Key           *Key    `json:"key,omitempty"`
	Seq           uint64  `json:"seq"`
	Discontinuity bool    `json:"discontinuity,omitempty"`
	Gap           bool    `json:"gap,omitempty"`
}

// Key 是 EXT-X-KEY 的解析结果。
type Key struct {
	Method string
	URI    string
	IV     []byte
}

// Playlist 是媒体播放列表的解析结果。
type Playlist struct {
	Segments []Segment
	Init     string
	FirstKey *Key
	Err      error
	duration float64
}

// ParsePlaylist 解析媒体播放列表。
func ParsePlaylist(txt, playlistURL string) Playlist {
	return ParseMediaPlaylist(txt, playlistURL)
}

func ParseMediaPlaylist(txt, playlistURL string) Playlist {
	decoded, sequence, err := decodePlaylist(txt)
	if err != nil {
		return Playlist{Err: err}
	}
	media, ok := decoded.(*playlist.Media)
	if !ok {
		return Playlist{Err: fmt.Errorf("需要 HLS 媒体播放列表")}
	}
	return mediaPlaylist(media, sequence, txt, playlistURL)
}

func mediaPlaylist(media *playlist.Media, sequence uint64, txt, playlistURL string) Playlist {
	init, keys, err := mediaTags(txt, playlistURL)
	if err != nil {
		return Playlist{Err: err}
	}
	if len(keys) != len(media.Segments) {
		return Playlist{Err: fmt.Errorf("HLS 分片序列无效")}
	}
	if uint64(len(keys)-1) > math.MaxUint64-sequence {
		return Playlist{Err: fmt.Errorf("HLS 分片序号溢出")}
	}
	out := Playlist{Init: init, Segments: make([]Segment, 0, len(media.Segments))}
	for i, segment := range media.Segments {
		key := keys[i]
		if out.FirstKey == nil {
			out.FirstKey = key
		}
		out.Segments = append(out.Segments, Segment{
			URL:           Resolve(playlistURL, segment.URI),
			Duration:      segment.Duration.Seconds(),
			Key:           key,
			Seq:           sequence + uint64(i),
			Discontinuity: segment.Discontinuity,
			Gap:           segment.Gap,
		})
		out.duration += segment.Duration.Seconds()
	}
	return out
}

func mediaTags(txt, baseURL string) (string, []*Key, error) {
	var init string
	var activeKey *Key
	var keys []*Key
	txt = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(txt), "\ufeff"))
	for txt != "" {
		var line string
		line, txt = primitives.ReadLine(txt)
		if line != "" && line[0] != '#' {
			keys = append(keys, activeKey)
			continue
		}
		tag, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		switch tag {
		case "#EXT-X-BYTERANGE":
			return "", nil, fmt.Errorf("不支持 EXT-X-BYTERANGE")
		case "#EXT-X-MAP":
			var attrs primitives.Attributes
			if err := attrs.Unmarshal(value); err != nil {
				return "", nil, fmt.Errorf("EXT-X-MAP：%w", err)
			}
			if _, ranged := attrs["BYTERANGE"]; ranged {
				return "", nil, fmt.Errorf("不支持 EXT-X-MAP BYTERANGE")
			}
			uri := Resolve(baseURL, attrs["URI"])
			if init != "" && uri != init {
				return "", nil, fmt.Errorf("不支持多个不同的 EXT-X-MAP URI")
			}
			if activeKey != nil {
				return "", nil, fmt.Errorf("不支持加密的 EXT-X-MAP")
			}
			init = uri
		case "#EXT-X-KEY":
			key := ParseKeyLine(line, baseURL)
			switch {
			case key.IV != nil && len(key.IV) != aes.BlockSize:
				return "", nil, fmt.Errorf("EXT-X-KEY IV 格式无效")
			case key.Method == "NONE":
				activeKey = nil
			case key.Method != "AES-128":
				return "", nil, fmt.Errorf("不支持 EXT-X-KEY METHOD=%q", key.Method)
			case key.URI == "":
				return "", nil, fmt.Errorf("AES-128 缺少 URI")
			default:
				activeKey = key
			}
		}
	}
	return init, keys, nil
}

// ParseKeyLine 解析一行 EXT-X-KEY。
func ParseKeyLine(line, playlistURL string) *Key {
	_, value, _ := strings.Cut(strings.TrimSpace(line), ":")
	var attrs primitives.Attributes
	if err := attrs.Unmarshal(value); err != nil {
		return &Key{}
	}
	iv, hasIV := attrs["IV"]
	return mediaKey(strings.ToUpper(attrs["METHOD"]), attrs["URI"], iv, hasIV, playlistURL)
}

func mediaKey(method, uri, iv string, hasIV bool, playlistURL string) *Key {
	key := &Key{Method: method}
	if uri = strings.TrimSpace(uri); uri != "" {
		key.URI = Resolve(playlistURL, uri)
	}
	if hasIV {
		key.IV = []byte{}
		if len(iv) > 2 && len(iv) <= 34 && strings.EqualFold(iv[:2], "0x") {
			digits := iv[2:]
			if decoded, err := hex.DecodeString(strings.Repeat("0", 32-len(digits)) + digits); err == nil {
				key.IV = decoded
			}
		}
	}
	return key
}

type LiveSegment struct {
	URI           string
	Duration      float64
	Discontinuity bool
	Gap           bool
}

func MarshalEventPlaylist(segments []LiveSegment, initURI string, endlist bool) ([]byte, error) {
	return marshalLivePlaylist(segments, initURI, playlist.MediaPlaylistTypeEvent, endlist)
}

func MarshalVODPlaylist(segments []LiveSegment, initURI string) ([]byte, error) {
	return marshalLivePlaylist(segments, initURI, playlist.MediaPlaylistTypeVOD, true)
}

func marshalLivePlaylist(segments []LiveSegment, initURI string, kind playlist.MediaPlaylistType, endlist bool) ([]byte, error) {
	media := playlist.Media{
		Version:        3,
		TargetDuration: 1,
		PlaylistType:   &kind,
		Endlist:        endlist,
		Segments:       make([]*playlist.MediaSegment, 0, len(segments)),
	}
	if initURI != "" {
		media.Version = 7
		media.Map = &playlist.MediaMap{URI: initURI}
	}
	for _, segment := range segments {
		duration := segment.Duration * float64(time.Second)
		if !(duration >= 1 && duration < float64(math.MaxInt64)) {
			return nil, fmt.Errorf("无效的 HLS 分片时长：%v", segment.Duration)
		}
		media.TargetDuration = max(media.TargetDuration, int(math.Ceil(segment.Duration)))
		media.Segments = append(media.Segments, &playlist.MediaSegment{
			URI:           segment.URI,
			Duration:      time.Duration(duration),
			Discontinuity: segment.Discontinuity,
			Gap:           segment.Gap,
		})
	}
	return media.Marshal()
}

// IVFromSeq 用分片序号生成 CBC 的 IV（HLS 规范默认行为）。
func IVFromSeq(seq uint64) []byte {
	iv := make([]byte, 16)
	for i := 15; i >= 8; i-- {
		iv[i] = byte(seq)
		seq >>= 8
	}
	return iv
}

// DecryptAES128 解密一个 AES-128-CBC 分片。
func DecryptAES128(blob, key, iv []byte) ([]byte, error) {
	if len(key) != 16 {
		return nil, apperr.New(apperr.CodeParse, fmt.Sprintf("AES key 长度异常: %d", len(key)))
	}
	if len(iv) != 16 {
		return nil, apperr.New(apperr.CodeParse, fmt.Sprintf("AES IV 长度异常: %d", len(iv)))
	}
	if len(blob)%aes.BlockSize != 0 {
		return nil, apperr.New(apperr.CodeParse, fmt.Sprintf("分片长度未按 16 字节对齐: %d", len(blob)))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeParse, "初始化 AES 失败", err)
	}
	out := make([]byte, len(blob))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, blob)
	return unpadPKCS7(out)
}

func unpadPKCS7(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, apperr.New(apperr.CodeParse, "PKCS#7 padding 无效")
	}
	n := int(b[len(b)-1])
	if n == 0 || n > aes.BlockSize || n > len(b) {
		return nil, apperr.New(apperr.CodeParse, "PKCS#7 padding 无效")
	}
	for i := len(b) - n; i < len(b); i++ {
		if int(b[i]) != n {
			return nil, apperr.New(apperr.CodeParse, "PKCS#7 padding 无效")
		}
	}
	return b[:len(b)-n], nil
}

// Resolve 按 RFC 3986 解析相对地址。
func Resolve(base, ref string) string {
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return b.ResolveReference(r).String()
}

// SegBaseName 取分片 URL 的文件名（忽略 query）。
func SegBaseName(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Path != "" {
		return path.Base(u.Path)
	}
	return "segment"
}

func labelOf(h int) string {
	if h > 0 {
		return fmt.Sprintf("%dp", h)
	}
	return "auto"
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
