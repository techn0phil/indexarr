package services

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"indexarr/internal/config"
	"indexarr/internal/repository"

	"github.com/rs/zerolog"
)

const sampleISOProbe = `{
  "streams": [
    {"codec_type":"video","codec_name":"hevc","width":3840,"height":2160,
     "avg_frame_rate":"24000/1001","color_primaries":"bt2020","color_transfer":"smpte2084",
     "bit_rate":"35000000"},
    {"codec_type":"audio","codec_name":"truehd","profile":"Dolby TrueHD + Dolby Atmos",
     "channels":8,"sample_rate":"48000","bit_rate":"4000000",
     "tags":{"language":"eng"},"disposition":{"default":1}},
    {"codec_type":"subtitle","codec_name":"hdmv_pgs_subtitle","tags":{"language":"fra"},
     "disposition":{"forced":1}},
    {"id":"0x1fff","codec_type":"audio","codec_name":"mp3","channels":0,"sample_rate":"0"},
    {"codec_type":"data","codec_name":"bin_data"}
  ],
  "format":{"duration":"7221.097867","size":"56736976896"}
}`

func setupFakeFFprobe(t *testing.T, path string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
if [ "$#" -ne 10 ] || [ "$1" != "-v" ] || [ "$2" != "error" ] || [ "$3" != "-print_format" ] || [ "$4" != "json" ] || [ "$5" != "-show_format" ] || [ "$6" != "-show_streams" ] || [ "$7" != "-show_entries" ] || [ "$8" != "stream_tags=language" ] || [ "$9" != "-i" ] || [ "${10}" != "bluray:$TEST_ISO_PATH" ]; then
  printf 'unexpected arguments\n' >&2
  exit 1
fi
printf '%s' "$TEST_PROBE_JSON"
`
	if err := os.WriteFile(filepath.Join(dir, "ffprobe"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("TEST_ISO_PATH", path)
	t.Setenv("TEST_PROBE_JSON", sampleISOProbe)
}

func TestExtractBlurayISO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Movie title.ISO")
	if err := os.WriteFile(path, []byte("iso contents"), 0o644); err != nil {
		t.Fatal(err)
	}
	setupFakeFFprobe(t, path)
	e := NewExtractor("mediainfo", 5)

	info, size, duration, err := e.ExtractBlurayISO(path)
	if err != nil {
		t.Fatal(err)
	}
	if size != 12 || duration != 7221 {
		t.Fatalf("size=%d duration=%d", size, duration)
	}
	if len(info.VideoTracks) != 1 || len(info.AudioTracks) != 1 || len(info.SubtitleTracks) != 1 {
		t.Fatalf("unexpected tracks: %+v", info)
	}
	video := info.VideoTracks[0]
	if video.Codec != "H.265" || video.Resolution != "3840x2160" || video.FPS < 23.975 || video.FPS > 23.977 || video.HDR != "HDR10" || video.ColorSpace != "BT.2020" || video.Bitrate != "35.0 Mbps" {
		t.Fatalf("unexpected video: %+v", video)
	}
	audio := info.AudioTracks[0]
	if audio.Codec != "TrueHD Atmos" || audio.Channels != "7.1" || audio.Language != "eng" || audio.SampleRate != "48000 Hz" || audio.Default != "Yes" {
		t.Fatalf("unexpected audio: %+v", audio)
	}
	sub := info.SubtitleTracks[0]
	if sub.Format != "PGS" || sub.Language != "fra" || sub.Forced != "Yes" || sub.Default != "No" {
		t.Fatalf("unexpected subtitle: %+v", sub)
	}
}

func TestExtractBlurayISOErrorsAndOptionalFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.iso")
	if err := os.WriteFile(path, []byte("iso"), 0o644); err != nil {
		t.Fatal(err)
	}
	setupFakeFFprobe(t, path)
	e := NewExtractor("mediainfo", 5)

	for _, tt := range []struct {
		name string
		json string
		want string
	}{
		{"invalid JSON", "{", "parse ffprobe JSON"},
		{"no video", `{"streams":[{"codec_type":"audio"}]}`, "no video streams"},
		{"only cover art", `{"streams":[{"codec_type":"video","disposition":{"attached_pic":1}}]}`, "no video streams"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TEST_PROBE_JSON", tt.json)
			if _, _, _, err := e.ExtractBlurayISO(path); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}

	t.Setenv("TEST_ISO_PATH", "wrong path")
	if _, _, _, err := e.ExtractBlurayISO(path); err == nil || !strings.Contains(err.Error(), "unexpected arguments") {
		t.Fatalf("expected ffprobe stderr in error, got %v", err)
	}
	t.Setenv("TEST_ISO_PATH", path)
	t.Setenv("TEST_PROBE_JSON", `{"streams":[{"codec_type":"video","codec_name":"h264","avg_frame_rate":"0/0","r_frame_rate":"25/1","side_data_list":[{"side_data_type":"DOVI configuration record"}]},{"codec_type":"audio","codec_name":"ac3","sample_rate":"0"}]}`)
	info, _, _, err := e.ExtractBlurayISO(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.VideoTracks[0].FPS != 25 || info.VideoTracks[0].HDR != "Dolby Vision" || info.VideoTracks[0].Codec != "H.264" || info.AudioTracks[0].SampleRate != "" || info.AudioTracks[0].Channels != "" {
		t.Fatalf("unexpected optional field mapping: %+v", info)
	}
}

func TestExtractBlurayISOTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.iso")
	if err := os.WriteFile(path, []byte("iso"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ffprobe"), []byte("#!/bin/sh\nexec /bin/sleep 10\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	e := NewExtractor("mediainfo", 5)
	e.timeout = 20 * time.Millisecond
	if _, _, _, err := e.ExtractBlurayISO(path); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout, got %v", err)
	}
}

func TestScannerProcessesBlurayISOAndRetriesFailures(t *testing.T) {
	logger := zerolog.New(io.Discard)
	previousLogger := config.GlobalLogger
	config.GlobalLogger = &logger
	t.Cleanup(func() { config.GlobalLogger = previousLogger })
	db := setupServicesTestDBWithMigrations(t)
	root := t.TempDir()
	path := filepath.Join(root, "Movie.2015.ISO")
	if err := os.WriteFile(path, []byte("iso contents"), 0o644); err != nil {
		t.Fatal(err)
	}
	setupFakeFFprobe(t, path)
	s := NewScanner(db, &config.Config{MediainfoPath: "does-not-exist", ScanTimeout: 5}, nil)

	t.Setenv("TEST_PROBE_JSON", "invalid")
	result, err := s.ScanPaths([]string{root}, nil)
	if err != nil || result.FilesFound != 1 || len(result.Errors) != 1 {
		t.Fatalf("expected scan to report failed ISO: result=%+v err=%v", result, err)
	}
	if exists, err := repository.MovieExistsByFilePath(db, path); err != nil || exists {
		t.Fatalf("failed probe should not insert movie: exists=%v error=%v", exists, err)
	}

	t.Setenv("TEST_PROBE_JSON", sampleISOProbe)
	result, err = s.ScanPaths([]string{root}, nil)
	if err != nil || result.FilesFound != 1 || len(result.Errors) != 0 {
		t.Fatalf("scan failed: result=%+v err=%v", result, err)
	}
	if result.MoviesAdded != 1 {
		t.Fatalf("MoviesAdded = %d, want 1", result.MoviesAdded)
	}
	var id int64
	if err := db.QueryRow("SELECT id FROM movies WHERE file_path = ?", path).Scan(&id); err != nil {
		t.Fatal(err)
	}
	movie, err := repository.GetMovieByID(db, id)
	if err != nil {
		t.Fatal(err)
	}
	if movie.FilePath != path || movie.Container != "iso" || movie.FileSize != 12 || movie.Duration != 120 || len(movie.MediaInfo.VideoTracks) != 1 || movie.MediaInfo.VideoTracks[0].HDR != "HDR10" || len(movie.MediaInfo.AudioTracks) != 1 || len(movie.MediaInfo.SubtitleTracks) != 1 {
		t.Fatalf("unexpected movie: %+v, media: %+v", movie, movie.MediaInfo)
	}
	t.Setenv("TEST_PROBE_JSON", "invalid")
	result, err = s.ScanPaths([]string{root}, nil)
	if err != nil || result.MoviesAdded != 0 || len(result.Errors) != 0 {
		t.Fatalf("duplicate scan: result=%+v err=%v", result, err)
	}
}
