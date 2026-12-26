package ffmpeg

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPathLookupPriority(t *testing.T) {
	t.Cleanup(func() {
		SetOverridePath("")
		SetSearchDirs()
	})
	dir := t.TempDir()
	stateBin := filepath.Join(dir, "state-bin")
	exeDir := filepath.Join(dir, "exe-dir")
	for _, d := range []string{stateBin, exeDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	makeBin := func(p string) string {
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	name := binaryName()
	exeFF := makeBin(filepath.Join(exeDir, name))
	stateFF := makeBin(filepath.Join(stateBin, name))
	envFF := makeBin(filepath.Join(dir, "env-"+name))
	ovFF := makeBin(filepath.Join(dir, "override-"+name))

	SetSearchDirs(stateBin, exeDir)
	t.Setenv("PAPAYA_DOWN_FFMPEG", "")
	SetOverridePath("")
	if got, ok := Path(); !ok || got != stateFF {
		t.Fatalf("stateBin priority = (%q, %v), want (%q, true)", got, ok, stateFF)
	}
	if err := os.Remove(stateFF); err != nil {
		t.Fatal(err)
	}
	if got, ok := Path(); !ok || got != exeFF {
		t.Fatalf("exeDir priority = (%q, %v), want (%q, true)", got, ok, exeFF)
	}
	t.Setenv("PAPAYA_DOWN_FFMPEG", envFF)
	if got, ok := Path(); !ok || got != envFF {
		t.Fatalf("env priority = (%q, %v), want (%q, true)", got, ok, envFF)
	}
	SetOverridePath(ovFF)
	if got, ok := Path(); !ok || got != ovFF {
		t.Fatalf("override priority = (%q, %v), want (%q, true)", got, ok, ovFF)
	}

	desc := Describe(context.Background())
	if !desc.Found || desc.Path != ovFF || desc.OS != runtime.GOOS || desc.Arch != runtime.GOARCH || desc.InstallDir != stateBin {
		t.Fatalf("Describe() = %+v", desc)
	}
}

func TestNormalizeModeAndIsTranscode(t *testing.T) {
	for _, tc := range []struct {
		input     string
		want      string
		transcode bool
	}{
		{" OFF ", ModeOff, false},
		{" HEVC_QSV ", ModeHEVCQSV, true},
		{"H264_QSV", ModeH264QSV, true},
		{"hevc_sw", ModeHEVCSW, true},
		{" h264_sw ", ModeH264SW, true},
		{"", ModeOff, false},
		{"unknown", ModeOff, false},
	} {
		if got := NormalizeMode(tc.input); got != tc.want {
			t.Errorf("NormalizeMode(%q) = %q, want %q", tc.input, got, tc.want)
		}
		if got := IsTranscode(tc.input); got != tc.transcode {
			t.Errorf("IsTranscode(%q) = %t, want %t", tc.input, got, tc.transcode)
		}
	}
}

func TestBuildArgs(t *testing.T) {
	for _, tc := range []struct {
		name            string
		mode            string
		source          string
		stdin, progress bool
		want            []string
	}{
		{
			name:   "copy ts file to MP4",
			mode:   "off",
			source: "input file.ts",
			want: []string{
				"-i", "input file.ts", "-c", "copy", "-bsf:a", "aac_adtstoasc",
				"-max_muxing_queue_size", "2048",
			},
		},
		{
			name:   "QSV from stdin to MP4 with progress",
			mode:   " HEVC_QSV ",
			source: "input file.ts",
			stdin:  true, progress: true,
			want: []string{
				"-progress", "pipe:2", "-nostats",
				"-f", "mpegts", "-i", "pipe:0",
				"-c:v", "hevc_qsv", "-preset", "medium", "-global_quality", "26", "-tag:v", "hvc1",
				"-c:a", "copy", "-bsf:a", "aac_adtstoasc", "-max_muxing_queue_size", "2048",
			},
		},
		{
			name:   "software H264 ts with two threads",
			mode:   "h264_sw",
			source: "input file.TS",
			want: []string{
				"-i", "input file.TS", "-c:v", "libx264", "-preset", "veryfast", "-crf", "20",
				"-c:a", "copy", "-bsf:a", "aac_adtstoasc", "-threads", "2",
				"-max_muxing_queue_size", "2048",
			},
		},
		{
			name:   "copy fMP4 omits aac_adtstoasc",
			mode:   "off",
			source: "input file.fmp4",
			want: []string{
				"-i", "input file.fmp4", "-c", "copy",
				"-max_muxing_queue_size", "2048",
			},
		},
		{
			name:   "transcode fMP4 omits aac_adtstoasc",
			mode:   "h264_sw",
			source: "input file.fmp4",
			want: []string{
				"-i", "input file.fmp4", "-c:v", "libx264", "-preset", "veryfast", "-crf", "20",
				"-c:a", "copy", "-threads", "2",
				"-max_muxing_queue_size", "2048",
			},
		},
		{
			name:   "transcode mp4 omits aac_adtstoasc",
			mode:   "hevc_qsv",
			source: "input.mp4",
			want: []string{
				"-i", "input.mp4", "-c:v", "hevc_qsv", "-preset", "medium", "-global_quality", "26", "-tag:v", "hvc1",
				"-c:a", "copy", "-max_muxing_queue_size", "2048",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const out = "output file.mp4"
			want := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, tc.want...)
			want = append(want, out)
			if got := BuildArgs(out, tc.mode, tc.stdin, tc.source, tc.progress); !reflect.DeepEqual(got, want) {
				t.Errorf("BuildArgs() =\n%q\nwant\n%q", got, want)
			}
		})
	}
}

func TestEncoders(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skipf("ffmpeg unavailable in PATH: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	names := Encoders(ctx)
	if len(names) == 0 {
		t.Fatal("Encoders returned no encoder names")
	}
	for _, name := range names {
		if name == "=" {
			t.Error("Encoders returned an ffmpeg legend entry")
		}
	}
}

func TestBuildArgsRealRemuxPreservesAudioAndSinglePassMP4(t *testing.T) {
	ffmpegPath, ok := Path()
	if !ok {
		t.Skip("ffmpeg unavailable")
	}
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skipf("ffprobe unavailable in PATH: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := func(t *testing.T, program string, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, program, args...)
		out, err := cmd.Output()
		if err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok {
				t.Fatalf("%s %q: %v\n%s", program, args, err, exitErr.Stderr)
			}
			t.Fatalf("%s %q: %v", program, args, err)
		}
		return out
	}

	dir := t.TempDir()
	tsPath := filepath.Join(dir, "input.ts")
	run(t, ffmpegPath, "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=30",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "2", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "14", "-g", "30",
		"-c:a", "aac", "-ac", "2", "-f", "mpegts", tsPath)
	firstPacket := run(t, ffprobePath, "-v", "error", "-select_streams", "v:0",
		"-read_intervals", "%+#1", "-show_entries", "packet=size,flags", "-of", "json", tsPath)
	var input struct {
		Packets []struct {
			Size  string
			Flags string
		}
	}
	if err := json.Unmarshal(firstPacket, &input); err != nil {
		t.Fatal(err)
	}
	if len(input.Packets) != 1 {
		t.Fatalf("expected one video packet, got %s", firstPacket)
	}
	packet := input.Packets[0]
	size, err := strconv.Atoi(packet.Size)
	if err != nil || size <= 64*1024 || !strings.Contains(packet.Flags, "K") {
		t.Fatalf("expected an initial video keyframe larger than 64 KiB, got %s", firstPacket)
	}

	for _, tc := range []struct {
		name      string
		fromStdin bool
	}{
		{name: "file", fromStdin: false},
		{name: "stdin-pipe", fromStdin: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(dir, "output-"+tc.name+".mp4")
			args := BuildArgs(out, ModeOff, tc.fromStdin, tsPath, false)
			cmd := exec.CommandContext(ctx, ffmpegPath, args...)
			if tc.fromStdin {
				inFile, err := os.Open(tsPath)
				if err != nil {
					t.Fatal(err)
				}
				defer inFile.Close()
				cmd.Stdin = inFile
			}
			if stderr, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("ffmpeg %q: %v\n%s", args, err, stderr)
			}
			streams := strings.Fields(string(run(t, ffprobePath, "-v", "error",
				"-show_entries", "stream=codec_name,codec_type", "-of", "csv=p=0", out)))
			if !slices.Contains(streams, "h264,video") || !slices.Contains(streams, "aac,audio") {
				t.Fatalf("expected H.264 video and AAC audio, got %q", streams)
			}
			boxes := topLevelMP4Boxes(t, out)
			if !slices.Contains(boxes, "ftyp") || !slices.Contains(boxes, "moov") || !slices.Contains(boxes, "mdat") || slices.Contains(boxes, "moof") {
				t.Fatalf("expected standard MP4 boxes (ftyp/mdat/moov without moof), got %v", boxes)
			}
		})
	}
}

func topLevelMP4Boxes(t *testing.T, path string) []string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}

	var boxes []string
	for offset := int64(0); offset < info.Size(); {
		var header [8]byte
		if _, err := file.ReadAt(header[:], offset); err != nil {
			t.Fatalf("read MP4 box header at %d: %v", offset, err)
		}
		boxType := string(header[4:])
		size := uint64(binary.BigEndian.Uint32(header[:4]))
		headerSize := uint64(len(header))
		remaining := uint64(info.Size() - offset)
		switch size {
		case 0:
			size = remaining
		case 1:
			if _, err := file.ReadAt(header[:], offset+8); err != nil {
				t.Fatalf("read extended MP4 box size at %d: %v", offset, err)
			}
			size = binary.BigEndian.Uint64(header[:])
			headerSize += 8
		}
		if size < headerSize || size > remaining {
			t.Fatalf("invalid %q box size %d at %d", boxType, size, offset)
		}
		boxes = append(boxes, boxType)
		offset += int64(size)
	}
	return boxes
}
