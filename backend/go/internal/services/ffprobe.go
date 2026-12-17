package services

import (
	"context"
	"encoding/json"
	"fmt"
	"indexarr/internal/models"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

type ffprobeOutput struct {
	Streams []struct {
		ID             string `json:"id"`
		CodecName      string `json:"codec_name"`
		CodecType      string `json:"codec_type"`
		Profile        string `json:"profile"`
		Width          int    `json:"width"`
		Height         int    `json:"height"`
		FrameRate      string `json:"avg_frame_rate"`
		RealFrameRate  string `json:"r_frame_rate"`
		BitRate        string `json:"bit_rate"`
		ColorPrimaries string `json:"color_primaries"`
		ColorTransfer  string `json:"color_transfer"`
		Channels       int    `json:"channels"`
		SampleRate     string `json:"sample_rate"`
		Tags           struct {
			Language string `json:"language"`
		} `json:"tags"`
		Disposition struct {
			Default     int `json:"default"`
			Forced      int `json:"forced"`
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
		SideData []struct {
			Type string `json:"side_data_type"`
		} `json:"side_data_list"`
	} `json:"streams"`
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

// ExtractBlurayISO probes the main Blu-ray title and uses the ISO's actual size.
func (e *Extractor) ExtractBlurayISO(filePath string) (*models.MediaInfo, int64, int, error) {
	stat, err := os.Stat(filePath)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("stat ISO: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), e.timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-print_format", "json",
		"-show_format", "-show_streams", "-show_entries", "stream_tags=language", "-i", "bluray:"+filePath)
	output, err := cmd.Output()
	releaseFileCache(filePath)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, 0, 0, fmt.Errorf("ffprobe timed out after %v", e.timeout)
		}
		if exitErr, ok := err.(*exec.ExitError); ok && len(exitErr.Stderr) > 0 {
			return nil, 0, 0, fmt.Errorf("ffprobe failed: %w: %s", err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return nil, 0, 0, fmt.Errorf("ffprobe failed: %w", err)
	}

	var probe ffprobeOutput
	if err := json.Unmarshal(output, &probe); err != nil {
		return nil, 0, 0, fmt.Errorf("parse ffprobe JSON: %w", err)
	}

	info := &models.MediaInfo{
		VideoTracks:    []models.VideoTrack{},
		AudioTracks:    []models.AudioTrack{},
		SubtitleTracks: []models.SubtitleTrack{},
	}
	for _, stream := range probe.Streams {
		// MPEG-TS null packets can be misidentified as an audio stream.
		if strings.EqualFold(stream.ID, "0x1fff") {
			continue
		}
		switch stream.CodecType {
		case "video":
			if stream.Disposition.AttachedPic != 0 {
				continue
			}
			format := stream.CodecName
			if format == "mpeg2video" || format == "mpeg1video" {
				format = "MPEG Video"
			}
			track := MediainfoTrack{Format: format, ColorPrimaries: stream.ColorPrimaries}
			hdr := ""
			if stream.ColorTransfer == "smpte2084" && strings.Contains(stream.ColorPrimaries, "2020") {
				hdr = "HDR10"
			}
			for _, sideData := range stream.SideData {
				if strings.Contains(strings.ToLower(sideData.Type), "dovi") {
					if hdr != "" {
						hdr = "Dolby Vision / " + hdr
					} else {
						hdr = "Dolby Vision"
					}
					break
				}
			}
			resolution := ""
			if stream.Width > 0 && stream.Height > 0 {
				resolution = fmt.Sprintf("%dx%d", stream.Width, stream.Height)
			}
			fps := parseFrameRate(stream.FrameRate)
			if fps == 0 {
				fps = parseFrameRate(stream.RealFrameRate)
			}
			info.VideoTracks = append(info.VideoTracks, models.VideoTrack{
				Codec:      e.parseVideoCodec(track),
				Resolution: resolution,
				FPS:        fps,
				Bitrate:    e.formatBitrate(stream.BitRate),
				HDR:        hdr,
				ColorSpace: e.parseColorSpace(track),
			})
		case "audio":
			track := MediainfoTrack{Format: stream.CodecName, CodecID: stream.CodecName, FormatCommercial: stream.Profile}
			channels := ""
			if stream.Channels > 0 {
				channels = e.parseChannels(MediainfoTrack{Channels: strconv.Itoa(stream.Channels)})
			}
			sampleRate := stream.SampleRate
			if sampleRate == "0" || sampleRate == "N/A" {
				sampleRate = ""
			}
			info.AudioTracks = append(info.AudioTracks, models.AudioTrack{
				Codec:      e.parseAudioCodec(track),
				Channels:   channels,
				Language:   e.formatLanguage(stream.Tags.Language),
				SampleRate: e.formatSampleRate(sampleRate),
				Bitrate:    e.formatBitrate(stream.BitRate),
				Default:    yesNo(stream.Disposition.Default),
			})
		case "subtitle":
			format := stream.CodecName
			if format == "hdmv_pgs_subtitle" {
				format = "PGS"
			}
			info.SubtitleTracks = append(info.SubtitleTracks, models.SubtitleTrack{
				Language: e.formatLanguage(stream.Tags.Language),
				Format:   format,
				Forced:   yesNo(stream.Disposition.Forced),
				Default:  yesNo(stream.Disposition.Default),
			})
		}
	}
	if len(info.VideoTracks) == 0 {
		return nil, 0, 0, fmt.Errorf("ffprobe found no video streams in ISO")
	}
	return info, stat.Size(), parseDuration(probe.Format.Duration), nil
}

func parseFrameRate(rate string) float64 {
	parts := strings.Split(rate, "/")
	if len(parts) != 2 {
		return parseFloat(rate)
	}
	numerator, err := strconv.ParseFloat(parts[0], 64)
	if err != nil {
		return 0
	}
	denominator, err := strconv.ParseFloat(parts[1], 64)
	if err != nil || denominator == 0 {
		return 0
	}

	// Round to 3 decimal places
	return math.Round((numerator/denominator)*1000) / 1000
}

func yesNo(value int) string {
	if value != 0 {
		return "Yes"
	}
	return "No"
}
