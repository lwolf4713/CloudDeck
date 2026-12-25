package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type mediaGrant struct {
	Drive, Path, Mount string
	Expiry             time.Time
}

func (s *Server) mediaLink(r *http.Request, drive, p string) (string, error) {
	token, e := randomHexStrict(24)
	if e != nil {
		return "", e
	}
	s.mu.Lock()
	now := time.Now()
	for k, v := range s.mediaGrants {
		if now.After(v.Expiry) {
			delete(s.mediaGrants, k)
		}
	}
	if len(s.mediaGrants) >= 512 {
		s.mu.Unlock()
		return "", errors.New("Too many active media links")
	}
	s.mediaGrants[token] = mediaGrant{drive, p, s.transfers.fingerprint(drive), now.Add(12 * time.Hour)}
	s.mu.Unlock()
	return s.effectiveBaseURL(r) + "/api/stream?" + url.Values{"driveId": {drive}, "path": {p}, "token": {token}}.Encode(), nil
}
func (s *Server) validMediaLink(r *http.Request, t string) bool {
	if r.URL.Path != "/api/stream" {
		return false
	}
	s.mu.RLock()
	g, ok := s.mediaGrants[t]
	s.mu.RUnlock()
	return ok && g.Mount != "" && s.transfers.fingerprint(g.Drive) == g.Mount && time.Now().Before(g.Expiry) && r.URL.Query().Get("driveId") == g.Drive && r.URL.Query().Get("path") == g.Path
}

func executable(name, custom string) (string, error) {
	custom = strings.TrimSpace(custom)
	if custom != "" {
		if !filepath.IsAbs(custom) {
			return "", errors.New("Choose an absolute executable path")
		}
		if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(custom), ".exe") {
			return "", errors.New("Select a Windows .exe file")
		}
		st, e := os.Stat(custom)
		if e != nil || !st.Mode().IsRegular() {
			return "", errors.New("Executable not found")
		}
		return custom, nil
	}
	names := map[string][]string{"vlc": {"vlc"}, "mpv": {"mpv"}, "potplayer": {"PotPlayerMini64", "PotPlayerMini"}, "qview": {"qView", "qview"}, "ffmpeg": {"ffmpeg"}}
	for _, n := range names[name] {
		if p, e := exec.LookPath(n); e == nil {
			return p, nil
		}
	}
	if runtime.GOOS == "windows" {
		paths := map[string][]string{"vlc": {"VideoLAN/VLC/vlc.exe"}, "potplayer": {"DAUM/PotPlayer/PotPlayerMini64.exe", "DAUM/PotPlayer/PotPlayerMini.exe"}, "qview": {"qView/qView.exe"}, "mpv": {"mpv/mpv.exe"}, "ffmpeg": {"ffmpeg/bin/ffmpeg.exe"}}
		for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LOCALAPPDATA")} {
			if root == "" {
				continue
			}
			for _, rel := range paths[name] {
				p := filepath.Join(root, filepath.FromSlash(rel))
				if st, e := os.Stat(p); e == nil && st.Mode().IsRegular() {
					return p, nil
				}
			}
		}
	}
	return "", errors.New("Player or FFmpeg not found; install it or set its executable path")
}
func playerPreference(st AppSettings, category string) (string, string) {
	switch category {
	case "audio":
		return st.AudioPlayer, st.AudioExecutable
	case "video":
		return st.VideoPlayer, st.VideoExecutable
	case "image":
		return st.ImageViewer, st.ImageExecutable
	}
	return "internal", ""
}
func (s *Server) handlePlayerOpen(w http.ResponseWriter, r *http.Request) {
	var q struct {
		DriveID string `json:"driveId"`
		Path    string `json:"path"`
		Player  string `json:"player"`
	}
	if !s.desktopMode {
		writeJSON(w, 409, map[string]string{"error": "External applications are available only in desktop mode"})
		return
	}
	if decodeJSON(r, &q) != nil {
		writeJSON(w, 400, map[string]string{"error": "Invalid request"})
		return
	}
	id, e := s.resolveDefaultDriveID(q.DriveID)
	if e != nil {
		autoHTTPError(w, e)
		return
	}
	q.DriveID = id
	d, e := s.getDriver(q.DriveID)
	if e != nil {
		autoHTTPError(w, e)
		return
	}
	f, e := d.Stat(r.Context(), q.Path)
	if e != nil || f.IsDir || !oneOf(f.Category, "video", "audio", "image") {
		writeJSON(w, 400, map[string]string{"error": "Media file required"})
		return
	}
	name, custom := playerPreference(s.store.GetSettings(), f.Category)
	if q.Player != "" && q.Player != name {
		if !oneOf(q.Player, "vlc", "mpv", "potplayer") {
			writeJSON(w, 400, map[string]string{"error": "Unsupported player"})
			return
		}
		name, custom = q.Player, ""
	}
	if name == "internal" || name == "" {
		writeJSON(w, 409, map[string]string{"error": "Internal player selected"})
		return
	}
	exe, e := executable(name, custom)
	if e != nil {
		autoHTTPError(w, e)
		return
	}
	arg := ""
	temp := ""
	if f.Category == "image" {
		if f.Size < 0 || f.Size > 128<<20 {
			writeJSON(w, 400, map[string]string{"error": "External image preview is limited to 128 MiB"})
			return
		}
		// A short-lived private copy; the image viewer receives no cloud credentials.
		if !oneOf(strings.ToLower(f.Ext), "jpg", "jpeg", "png", "gif", "webp", "bmp", "ico", "heic", "avif", "tiff") {
			writeJSON(w, 400, map[string]string{"error": "Unsupported external image format"})
			return
		}
		dir := filepath.Join(s.store.DataDir(), "media-cache")
		if e = os.MkdirAll(dir, 0700); e != nil {
			autoHTTPError(w, e)
			return
		}
		old, _ := os.ReadDir(dir)
		for _, entry := range old {
			if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && strings.HasPrefix(entry.Name(), "preview-") && time.Since(info.ModTime()) > 24*time.Hour {
				_ = os.Remove(filepath.Join(dir, entry.Name()))
			}
		}
		rc, _, _, err := d.Open(r.Context(), q.Path, 0, 0)
		if err != nil {
			autoHTTPError(w, err)
			return
		}
		defer rc.Close()
		file, err := os.CreateTemp(dir, "preview-*."+strings.ToLower(f.Ext))
		if err != nil {
			autoHTTPError(w, err)
			return
		}
		temp = file.Name()
		n, err := io.Copy(file, io.LimitReader(&contextReader{ctx: r.Context(), r: rc}, f.Size+1))
		ce := file.Close()
		if err != nil || ce != nil || n != f.Size {
			os.Remove(temp)
			writeJSON(w, 400, map[string]string{"error": "Could not prepare complete image"})
			return
		}
		arg = temp
	} else {
		arg, e = s.mediaLink(r, q.DriveID, q.Path)
		if e != nil {
			autoHTTPError(w, e)
			return
		}
	}
	cmd := exec.Command(exe, arg)
	configureMediaCommand(cmd)
	if e = cmd.Start(); e != nil {
		if temp != "" {
			os.Remove(temp)
		}
		autoHTTPError(w, e)
		return
	}
	go func() { _ = cmd.Wait() }()
	writeJSON(w, 200, map[string]bool{"ok": true})
}
func oneOf(s string, a ...string) bool {
	for _, v := range a {
		if s == v {
			return true
		}
	}
	return false
}
func (s *Server) handleMediaStatus(w http.ResponseWriter, r *http.Request) {
	st := s.store.GetSettings()
	out := map[string]any{"desktop": s.desktopMode}
	for _, n := range []string{"vlc", "qview", "mpv", "potplayer", "ffmpeg"} {
		p := ""
		switch {
		case n == "ffmpeg":
			p = st.FFmpegPath
		case st.VideoPlayer == n && st.VideoExecutable != "":
			p = st.VideoExecutable
		case st.AudioPlayer == n && st.AudioExecutable != "":
			p = st.AudioExecutable
		case st.ImageViewer == n && st.ImageExecutable != "":
			p = st.ImageExecutable
		}
		exe, e := executable(n, p)
		out[n] = map[string]any{"available": e == nil, "path": exe}
	}
	writeJSON(w, 200, out)
}
func (s *Server) handleMediaTranscode(w http.ResponseWriter, r *http.Request) {
	if !s.desktopMode {
		http.Error(w, "Transcoding is available only in desktop mode", 409)
		return
	}
	st := s.store.GetSettings()
	if !st.FFmpegEnabled {
		http.Error(w, "Enable FFmpeg in Settings first", 409)
		return
	}
	select {
	case s.transcodeSlot <- struct{}{}:
		defer func() { <-s.transcodeSlot }()
	default:
		http.Error(w, "Another transcode is running", 429)
		return
	}
	exe, e := executable("ffmpeg", st.FFmpegPath)
	if e != nil {
		http.Error(w, redactError(e), 409)
		return
	}
	d, e := s.getDriver(r.URL.Query().Get("driveId"))
	if e != nil {
		http.Error(w, "Drive not found", 404)
		return
	}
	p := r.URL.Query().Get("path")
	f, e := d.Stat(r.Context(), p)
	if e != nil || f.IsDir || f.Category != "video" || f.Size <= 0 || f.Size > 20<<30 || !oneOf(strings.ToLower(path.Ext(f.Name)), ".mp4", ".mkv", ".webm", ".avi", ".mov", ".m4v", ".mpeg", ".mpg", ".ts", ".flv", ".wmv") {
		http.Error(w, "Unsupported video format or size", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Hour)
	defer cancel()
	rc, _, _, e := d.Open(ctx, p, 0, 0)
	if e != nil {
		http.Error(w, "Could not open source", 502)
		return
	}
	defer rc.Close()
	// Pipe-only input forbids FFmpeg's demuxers from fetching other files or URLs.
	cmd := exec.CommandContext(ctx, exe, "-hide_banner", "-loglevel", "error", "-nostdin", "-protocol_whitelist", "pipe", "-i", "pipe:0", "-map", "0:v:0", "-map", "0:a:0?", "-threads", "2", "-c:v", "libx264", "-preset", "veryfast", "-vf", "scale='min(1280,iw)':-2", "-c:a", "aac", "-b:a", "128k", "-movflags", "frag_keyframe+empty_moov+default_base_moof", "-f", "mp4", "pipe:1")
	configureMediaCommand(cmd)
	cmd.Stdin = io.LimitReader(rc, f.Size)
	stdout, e := cmd.StdoutPipe()
	if e != nil {
		http.Error(w, "FFmpeg output unavailable", 500)
		return
	}
	cmd.Stderr = io.Discard
	if e = cmd.Start(); e != nil {
		http.Error(w, "FFmpeg launch failed", 500)
		return
	}
	buf := make([]byte, 32768)
	n, e := stdout.Read(buf)
	if n == 0 {
		cancel()
		_ = cmd.Wait()
		http.Error(w, "FFmpeg could not decode this input", 422)
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(200)
	_, we := w.Write(buf[:n])
	if we == nil {
		_, we = io.Copy(w, stdout)
	}
	if we != nil || e != nil {
		cancel()
	}
	_ = cmd.Wait()
}
func (s *Server) handleMediaLink(w http.ResponseWriter, r *http.Request) {
	var q struct {
		DriveID string `json:"driveId"`
		Path    string `json:"path"`
	}
	if decodeJSON(r, &q) != nil {
		writeJSON(w, 400, map[string]string{"error": "Invalid request"})
		return
	}
	id, e := s.resolveDefaultDriveID(q.DriveID)
	if e != nil {
		autoHTTPError(w, e)
		return
	}
	d, e := s.getDriver(id)
	if e != nil {
		autoHTTPError(w, e)
		return
	}
	f, e := d.Stat(r.Context(), q.Path)
	if e != nil || f.IsDir {
		writeJSON(w, 404, map[string]string{"error": "File not found"})
		return
	}
	link, e := s.mediaLink(r, id, q.Path)
	if e != nil {
		autoHTTPError(w, e)
		return
	}
	writeJSON(w, 200, map[string]string{"url": link})
}
