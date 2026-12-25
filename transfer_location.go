package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"clouddeck/drivers"
)

// Only stable completed history records can open a host folder. No API accepts
// an arbitrary local path or executable command for this purpose.
type TransferLocation struct {
	Kind             string `json:"kind"`
	DriveID          string `json:"driveId,omitempty"`
	Directory        string `json:"directory"`
	FilePath         string `json:"filePath"`
	DisplayPath      string `json:"displayPath"`
	CanReveal        bool   `json:"canReveal"`
	FileMissing      bool   `json:"fileMissing,omitempty"`
	DirectoryMissing bool   `json:"directoryMissing,omitempty"`
}

func (s *Server) transferLocation(id string) (TransferLocation, error) {
	var rec TransferRecord
	_, history := s.transfers.List()
	for _, r := range history {
		if r.ID == id && r.Status == "completed" {
			rec = r
			break
		}
	}
	if rec.ID == "" {
		return TransferLocation{}, os.ErrNotExist
	}
	if rec.Direction == "download" {
		if !filepath.IsAbs(rec.LocalPath) || filepath.Clean(rec.LocalPath) == filepath.Dir(filepath.Clean(rec.LocalPath)) {
			return TransferLocation{}, errors.New("历史记录缺少有效的本地文件路径")
		}
		file := filepath.Clean(rec.LocalPath)
		dir := filepath.Dir(file)
		if rec.IsFolder {
			dir = file
		}
		out := TransferLocation{Kind: "local", Directory: dir, FilePath: file, DisplayPath: dir, CanReveal: s.revealFolder != nil}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			out.DirectoryMissing = true
			out.CanReveal = false
		}
		if st, err := os.Stat(file); err != nil || st.IsDir() != rec.IsFolder {
			out.FileMissing = true
		}
		return out, nil
	}
	drive, p := rec.DriveID, rec.RemotePath
	switch rec.Direction {
	case "upload":
	case "cross":
		drive, p = rec.TargetDriveID, rec.TargetPath
	default:
		return TransferLocation{}, errors.New("不支持此历史记录的传输类型")
	}
	if drive == "" || p == "" || !strings.HasPrefix(p, "/") {
		return TransferLocation{}, errors.New("历史记录缺少目标网盘或路径")
	}
	cfg, ok := s.store.GetDrive(drive)
	if !ok {
		return TransferLocation{}, errors.New("目标网盘已移除，请重新挂载；原始记录仍保留")
	}
	p, err := drivers.CleanRemotePath(p)
	if err != nil || p == "/" {
		return TransferLocation{}, errors.New("历史记录中的目标路径无效")
	}
	dir := path.Dir(p)
	if rec.IsFolder {
		dir = p
	}
	return TransferLocation{Kind: "drive", DriveID: drive, Directory: dir, FilePath: p, DisplayPath: cfg.Name + ":" + dir}, nil
}
func (s *Server) handleTransferLocation(w http.ResponseWriter, r *http.Request, id, action string) {
	loc, err := s.transferLocation(id)
	if err != nil {
		status := http.StatusConflict
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": redactError(err)})
		return
	}
	if action == "reveal" {
		if loc.Kind != "local" || !loc.CanReveal || loc.DirectoryMissing {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "本地目录已不存在或当前运行模式不支持打开系统文件夹。请复制记录路径。"})
			return
		}
		if err = s.revealFolder(loc.Directory); err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": fmt.Sprintf("无法打开本地目录：%s", redactError(err))})
			return
		}
	}
	writeJSON(w, 200, loc)
}
