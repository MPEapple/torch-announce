package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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

	// 和附件一样走流式解析，不用 r.FormFile：后者会先把整个 multipart
	// 落到系统临时目录，再复制一份进来，等于写两遍磁盘。
	part, err := firstFilePart(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "请求必须是 multipart/form-data")
		return
	}
	if part == nil {
		writeError(w, http.StatusBadRequest, "没有收到文件")
		return
	}
	defer part.Close()

	head := make([]byte, 512)
	n, rerr := io.ReadFull(part, head)
	if rerr != nil && rerr != io.ErrUnexpectedEOF {
		writeError(w, http.StatusBadRequest, "读取文件失败")
		return
	}
	head = head[:n]

	ext, ok := allowedImage[detectType(head)]
	if !ok {
		writeError(w, http.StatusUnsupportedMediaType, "只支持 PNG / JPEG / GIF / WebP")
		return
	}

	if err := os.MkdirAll(s.mediaDir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "创建媒体目录失败")
		return
	}
	// 配额要在建临时文件之前算：临时文件就在这个目录里，建完再扫会把自己也算进去。
	used, err := storageUsage(s.mediaDir, s.filesDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "统计存储用量失败")
		return
	}
	tmp, err := os.CreateTemp(s.mediaDir, "upload-*")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "写入失败")
		return
	}
	tmpPath := tmp.Name()
	drop := func() {
		tmp.Close()
		os.Remove(tmpPath)
	}

	// 哈希必须覆盖整张图。只算读出来的这 512 字节头，会让前 512 字节相同的
	// 两张图撞成同一个名字，第二张直接复用第一张的地址，用户看到的是串图。
	// 写入结果单独放一个变量：叠在上面的 err 会被中间的成功操作改成 nil，
	// 小图（< 512 字节，ReadFull 返回 ErrUnexpectedEOF）就会漏判成失败。
	hasher := sha256.New()
	dst := io.MultiWriter(tmp, hasher)
	var werr error
	var copied int64
	if _, werr = dst.Write(head); werr == nil {
		copied, werr = io.Copy(dst, part)
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		drop()
		var maxErr *http.MaxBytesError
		if errors.As(werr, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge,
				"图片超过 "+humanSize(maxUploadBytes)+" 上限")
			return
		}
		writeError(w, http.StatusInternalServerError, "写入失败")
		return
	}

	total := int64(n) + copied
	if used+total > s.maxStorage {
		drop()
		writeError(w, http.StatusInsufficientStorage,
			fmt.Sprintf("存储已用 %d MB，配额 %d MB（附件与图片合并计算）", used>>20, s.maxStorage>>20))
		return
	}

	name := hex.EncodeToString(hasher.Sum(nil)[:8]) + ext
	dest := filepath.Join(s.mediaDir, name)
	if _, statErr := os.Stat(dest); statErr == nil {
		os.Remove(tmpPath) // 同一张图已经在了
	} else if err := os.Rename(tmpPath, dest); err != nil {
		drop()
		writeError(w, http.StatusInternalServerError, "写入失败")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]string{
		"url":  s.absoluteURL(r, "/media/"+name),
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
