package main

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// storageUsage 统计附件与图片两个目录的已用字节。
// 只算 files 会漏掉图片：图片同样是一个能塞满磁盘的口子。
func storageUsage(dirs ...string) (int64, error) {
	var total int64
	for _, d := range dirs {
		n, err := dirSize(d)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// cleanStaleTemps 删掉上次被强杀留下的 upload-* 临时文件。
// 它们不会再被任何请求用到，却会一直算进配额，表现就是"没传几个文件却超限"。
func cleanStaleTemps(dir string, maxAge time.Duration, now time.Time) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "upload-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		// 还在写的临时文件是多长时间内都可能出现的，只清明显放旧了的。
		if now.Sub(info.ModTime()) < maxAge {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err == nil {
			removed++
		}
	}
	return removed
}

// orphanFile 是一个磁盘上存在、但没有任何公告引用的文件。
type orphanFile struct {
	URL     string    `json:"url"`
	Kind    string    `json:"kind"` // media | file
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
	path    string    // 绝对路径，不进 JSON
}

func refKey(kind, dir, name string) string {
	if kind == "media" {
		return "media/" + name
	}
	return "file/" + dir + "/" + name
}

var (
	bodyFileRef  = regexp.MustCompile(`/files/([a-f0-9]{16})/([^\s)"'<>\]]+)`)
	bodyMediaRef = regexp.MustCompile(`/media/([a-f0-9]{16}\.(?:png|jpg|gif|webp))`)
)

// referencedKeys 收集所有公告引用到的文件。
// 除了 Media/Attachments 字段，还要扫正文：附件经常只在正文里写一次链接，
// 只看字段会把它当成孤儿删掉，公告里的下载链接直接 404。
func referencedKeys(items []Announcement) map[string]bool {
	refs := make(map[string]bool)

	add := func(raw string) {
		path := strings.TrimSpace(raw)
		if i := strings.Index(path, "://"); i >= 0 {
			rest := path[i+3:]
			if j := strings.Index(rest, "/"); j >= 0 {
				path = rest[j:]
			} else {
				return
			}
		}
		path = strings.SplitN(path, "?", 2)[0]
		path = strings.SplitN(path, "#", 2)[0]
		switch {
		case strings.HasPrefix(path, "/media/"):
			refs["media/"+strings.TrimPrefix(path, "/media/")] = true
		case strings.HasPrefix(path, "/files/"):
			rest := strings.TrimPrefix(path, "/files/")
			parts := strings.SplitN(rest, "/", 2)
			if len(parts) != 2 {
				return
			}
			name := parts[1]
			if dec, err := url.PathUnescape(name); err == nil {
				name = dec
			}
			refs["file/"+parts[0]+"/"+name] = true
		}
	}

	for _, a := range items {
		for _, m := range a.Media {
			add(m.URL)
		}
		for _, f := range a.Attachments {
			add(f.URL)
		}
		for _, m := range bodyFileRef.FindAllStringSubmatch(a.Body, -1) {
			name := m[2]
			if dec, err := url.PathUnescape(name); err == nil {
				name = dec
			}
			refs["file/"+m[1]+"/"+name] = true
		}
		for _, m := range bodyMediaRef.FindAllStringSubmatch(a.Body, -1) {
			refs["media/"+m[1]] = true
		}
	}
	return refs
}

// collectOrphans 扫磁盘挑出无人引用的文件。只读，不动任何东西。
func collectOrphans(mediaDir, filesDir string, refs map[string]bool) ([]orphanFile, error) {
	var out []orphanFile

	mediaEntries, err := os.ReadDir(mediaDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, e := range mediaEntries {
		if e.IsDir() || !mediaName.MatchString(e.Name()) {
			continue
		}
		if refs[refKey("media", "", e.Name())] {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, orphanFile{
			URL:     "/media/" + e.Name(),
			Kind:    "media",
			Size:    info.Size(),
			ModTime: info.ModTime(),
			path:    filepath.Join(mediaDir, e.Name()),
		})
	}

	hashDirs, err := os.ReadDir(filesDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, d := range hashDirs {
		if !d.IsDir() || !hashDirPattern.MatchString(d.Name()) {
			continue
		}
		files, err := os.ReadDir(filepath.Join(filesDir, d.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			if refs[refKey("file", d.Name(), f.Name())] {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			out = append(out, orphanFile{
				URL:     "/files/" + d.Name() + "/" + url.PathEscape(f.Name()),
				Kind:    "file",
				Size:    info.Size(),
				ModTime: info.ModTime(),
				path:    filepath.Join(filesDir, d.Name(), f.Name()),
			})
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ModTime.After(out[j].ModTime) })
	return out, nil
}

// handleOrphans 只报告，不删除：删文件是破坏性操作，得由人看过再决定。
func (s *Server) handleOrphans(w http.ResponseWriter, r *http.Request) {
	list, err := collectOrphans(s.mediaDir, s.filesDir, referencedKeys(s.store.List()))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "扫描存储目录失败")
		return
	}
	var total int64
	for _, o := range list {
		total += o.Size
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count": len(list),
		"bytes": total,
		"files": list,
	})
}

// handleOrphanCleanup 真删。必须显式 confirm=1，避免手滑一个 DELETE 就清库。
func (s *Server) handleOrphanCleanup(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("confirm") != "1" {
		writeError(w, http.StatusBadRequest, "这会永久删除文件，确认无误后带 confirm=1 再请求")
		return
	}
	list, err := collectOrphans(s.mediaDir, s.filesDir, referencedKeys(s.store.List()))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "扫描存储目录失败")
		return
	}
	deleted, freed := 0, int64(0)
	for _, o := range list {
		if err := os.Remove(o.path); err == nil {
			deleted++
			freed += o.Size
		}
	}
	removeEmptyHashDirs(s.filesDir)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted, "bytes": freed})
}

// removeEmptyHashDirs 清掉空掉的 hash 目录：删完文件留在那儿只会让目录越积越多。
func removeEmptyHashDirs(filesDir string) {
	entries, err := os.ReadDir(filesDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !hashDirPattern.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(filesDir, e.Name())
		if inner, err := os.ReadDir(dir); err == nil && len(inner) == 0 {
			os.Remove(dir)
		}
	}
}
