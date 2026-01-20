package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type stats struct {
	converted int
	skipped   int
	failed    int
}

type videoEncoder struct {
	name    string
	args    []string
	usesGPU bool
}

func main() {
	root := mustWorkingDir()
	ffmpegPath := mustFFmpegPath(root)

	encoder, note := pickVideoEncoder(ffmpegPath)
	fmt.Printf("Preferred video encoder: %s\n", encoder.name)
	if note != "" {
		fmt.Println(note)
	}

	s, err := convertAll(root, ffmpegPath, encoder)
	if err != nil {
		fmt.Println("Fatal walk error:", err)
		os.Exit(1)
	}

	printStats(s)
	maybePauseOnExit(s)
}

func mustWorkingDir() string {
	root, err := os.Getwd()
	if err != nil {
		fmt.Println("Can't get working dir:", err)
		os.Exit(1)
	}
	return root
}

func mustFFmpegPath(root string) string {
	ffmpegPath := filepath.Join(root, "ffmpeg.exe")
	if _, err := os.Stat(ffmpegPath); err != nil {
		fmt.Println("ffmpeg.exe not found in root folder:", ffmpegPath)
		fmt.Println("Put ffmpeg.exe next to video-capcut.exe")
		os.Exit(1)
	}
	return ffmpegPath
}

func pickVideoEncoder(ffmpegPath string) (videoEncoder, string) {
	if !ffmpegHasEncoder(ffmpegPath, "h264_nvenc") {
		return cpuEncoder(), ""
	}

	ok, detail := canUseNVENC(ffmpegPath)
	if ok {
		return nvencEncoder(), ""
	}

	msg := "NVENC is present, but not usable; falling back to CPU (libx264)."
	if firstLine := firstLine(detail); firstLine != "" {
		msg += " " + firstLine
	}
	return cpuEncoder(), msg
}

func cpuEncoder() videoEncoder {
	return videoEncoder{
		name: "libx264",
		args: []string{
			"-preset", "fast",
			"-crf", "23",
		},
	}
}

func nvencEncoder() videoEncoder {
	return videoEncoder{
		name:    "h264_nvenc",
		usesGPU: true,
		args: []string{
			"-preset", "p4",
			"-tune", "hq",
			"-rc", "vbr",
			"-cq", "23",
			"-b:v", "0",
		},
	}
}

func ffmpegHasEncoder(ffmpegPath, encoder string) bool {
	out, err := exec.Command(ffmpegPath, "-hide_banner", "-encoders").CombinedOutput()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), encoder)
}

func canUseNVENC(ffmpegPath string) (bool, string) {
	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-f", "lavfi",
		// NVENC has a minimum supported frame size; keep this safely above it.
		"-i", "testsrc=size=160x160:rate=30",
		"-frames:v", "1",
		"-vf", "format=yuv420p",
		"-c:v", "h264_nvenc",
		"-f", "null",
		"-",
	}

	out, err := exec.Command(ffmpegPath, args...).CombinedOutput()
	if err != nil {
		return false, strings.TrimSpace(string(out))
	}
	return true, ""
}

func convertAll(root, ffmpegPath string, encoder videoEncoder) (stats, error) {
	var s stats

	err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			fmt.Println("Walk error:", walkErr)
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !isConvertibleVideo(path) {
			return nil
		}

		out := outputMP4Path(path)
		if fileExists(out) {
			fmt.Println("Skip (already exists):", out)
			s.skipped++
			return nil
		}

		fmt.Println("Convert:", path)
		if err := convertOne(ffmpegPath, path, out, &encoder); err != nil {
			_ = os.Remove(out)
			fmt.Println("ERROR:", err)
			s.failed++
			return nil
		}

		fmt.Println("OK:", out)
		s.converted++
		return nil
	})

	return s, err
}

func isConvertibleVideo(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".mov" || ext == ".mkv"
}

func outputMP4Path(in string) string {
	ext := filepath.Ext(in)
	return strings.TrimSuffix(in, ext) + ".mp4"
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func convertOne(ffmpegPath, in, out string, encoder *videoEncoder) error {
	args := buildFFmpegArgs(in, out, *encoder)
	if err := run(ffmpegPath, args, true); err == nil {
		return nil
	} else if !encoder.usesGPU {
		return err
	}

	fmt.Println("NVENC failed for this file; retrying with CPU (libx264)...")
	return run(ffmpegPath, buildFFmpegArgs(in, out, cpuEncoder()), true)
}

func buildFFmpegArgs(in, out string, encoder videoEncoder) []string {
	// CapCut-friendly: MP4 + H.264 + AAC + yuv420p + faststart.
	args := []string{
		"-hide_banner",
		"-loglevel", "warning",
		"-stats",
		"-stats_period", "1",
		"-y",
		"-i", in,
		"-map", "0:v:0",
		"-map", "0:a?",
		"-c:v", encoder.name,
	}
	args = append(args, encoder.args...)
	args = append(args,
		"-pix_fmt", "yuv420p",
		"-c:a", "aac",
		"-movflags", "+faststart",
		out,
	)
	return args
}

func run(exe string, args []string, attachIO bool) error {
	cmd := exec.Command(exe, args...)
	if attachIO {
		cmd.Stdout = os.Stdout
		// ffmpeg writes progress to stderr; in PowerShell that looks like "errors".
		// Redirect to stdout so the console doesn't get spammed with red error records.
		cmd.Stderr = os.Stdout
		return cmd.Run()
	}
	return cmd.Run()
}

func maybePauseOnExit(s stats) {
	if s.failed == 0 {
		return
	}
	if os.Getenv("VIDEO_CAPCUT_NO_PAUSE") != "" {
		return
	}
	if !stdinIsInteractive() {
		return
	}

	fmt.Print("Press Enter to exit...")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}

func stdinIsInteractive() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

func printStats(s stats) {
	fmt.Println("----")
	fmt.Println("Done.")
	fmt.Println("Converted:", s.converted)
	fmt.Println("Skipped:", s.skipped)
	fmt.Println("Failed:", s.failed)
}
