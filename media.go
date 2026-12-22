package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const maxUploadBytes = 10 << 20

// 只认这几种。SVG 直接排除：它可以带脚本，放进 WebView 就是可执行的注入点。
var allowedImage = map[string]string{
	"image/png":  ".png",
	"image/jpeg": ".jpg",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

var mediaName = regexp.MustCompile(`^[a-f0-9]{16}\.(png|jpg|gif|webp)$`)

// handleUpload 收一张图，按内容哈希命名，同样的图重复上传不会占两份空间。
func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	file, _, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "没有收到文件，或文件超过 10 MB")
		return
	}
	defer file.Close()

	head := make([]byte, 512)
	n, err := io.ReadFull(file, head)
	if err != nil && err != io.ErrUnexpectedEOF {
		writeError(w, http.StatusBadRequest, "读取文件失败")
		return
	}
	head = head[:n]

	ext, ok := allowedImage[detectType(head)]
	if !ok {
		writeError(w, http.StatusUnsupportedMediaType, "只支持 PNG / JPEG / GIF / WebP")
		return
	}

	sum := sha256.Sum256(head)
	name := hex.EncodeToString(sum[:8]) + ext
	path := filepath.Join(s.mediaDir, name)

	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := os.MkdirAll(s.mediaDir, 0o755); err != nil {
			writeError(w, http.StatusInternalServerError, "创建媒体目录失败")
			return
		}
		// 头部已经在内存里，剩余内容边读边写临时文件，最后改名，避免半截文件被访问到。
		tmp := path + ".tmp"
		dst, err := os.Create(tmp)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "写入失败")
			return
		}
		_, err = dst.Write(head)
		if err == nil {
			_, err = io.Copy(dst, file)
		}
		if cerr := dst.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(tmp)
			writeError(w, http.StatusInternalServerError, "写入失败")
			return
		}
		if err := os.Rename(tmp, path); err != nil {
			os.Remove(tmp)
			writeError(w, http.StatusInternalServerError, "写入失败")
			return
		}
	}

	writeJSON(w, http.StatusCreated, map[string]string{
		"url":  s.mediaURL(r, name),
		"kind": strings.TrimPrefix(ext, "."),
	})
}

func (s *Server) handleMediaFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !mediaName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(s.mediaDir, name)
	if _, err := os.Stat(path); err != nil {
		http.NotFound(w, r)
		return
	}
	// 名字就是内容哈希，可以永久缓存。
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeFile(w, r, path)
}

// mediaURL 决定返回给管理页的地址形态。
// "auto" 是按当次请求推断——云应用装完才知道自己被分到什么域名，
// 让用户回头再改 BASE_URL 很容易忘，直接跟着请求走最省事。
func (s *Server) mediaURL(r *http.Request, name string) string {
	switch s.baseURL {
	case "auto":
		scheme := r.Header.Get("X-Forwarded-Proto")
		if scheme == "" {
			scheme = "https"
		}
		return scheme + "://" + r.Host + "/media/" + name
	case "":
		return "/media/" + name
	default:
		return strings.TrimRight(s.baseURL, "/") + "/media/" + name
	}
}

// 不用 http.DetectContentType：它会把 WebP 有时判成 octet-stream，
// 这里只看魔数，行为可预期。
func detectType(b []byte) string {
	switch {
	case len(b) >= 8 && string(b[:8]) == "\x89PNG\r\n\x1a\n":
		return "image/png"
	case len(b) >= 3 && b[0] == 0xff && b[1] == 0xd8 && b[2] == 0xff:
		return "image/jpeg"
	case len(b) >= 6 && (string(b[:6]) == "GIF87a" || string(b[:6]) == "GIF89a"):
		return "image/gif"
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp"
	}
	return ""
}

// handlePreview 让管理页用同一套渲染器预览，避免"编辑器里一个样、客户端里另一个样"。
func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Body   string `json:"body"`
		Format string `json:"format"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes)).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	body, err := renderBody(Announcement{Body: in.Body, Format: in.Format})
	if err != nil {
		writeError(w, http.StatusBadRequest, "渲染失败")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(body))
}

// handlePostPage 给 WebView 直接用的整页 HTML，客户端不必自己渲染 Markdown。
func (s *Server) handlePostPage(w http.ResponseWriter, r *http.Request) {
	a, err := s.store.Get(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	page, err := renderPostPage(a)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "渲染失败")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=60")
	_, _ = w.Write([]byte(page))
}
