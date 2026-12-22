package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

// 附件不做格式白名单：公告里挂什么都有可能，日志、存档、整合包、脚本都算。
// 代价是下载时必须强制 octet-stream，绝不让浏览器按内容去解释它。
var (
	hashDirPattern = regexp.MustCompile(`^[a-f0-9]{16}$`)
	badNameChars   = `/\:*?"<>|`
)

// handleFileUpload 收任意文件，流式写盘并同时算哈希，不把整个文件读进内存。
func (s *Server) handleFileUpload(w http.ResponseWriter, r *http.Request) {
	// 多留 1 MB 给 multipart 边界和文件名，超出的部分由后面的长度判断兜住。
	r.Body = http.MaxBytesReader(w, r.Body, s.maxFile+(1<<20))

	// 用 MultipartReader 而不是 r.FormFile：FormFile 会先让 net/http 把整个
	// multipart 落盘到系统临时目录（32 MB 以上必然如此），再复制一份到我们自己的
	// 临时文件。默认上限 100 MB，等于每次上传写两遍磁盘、占双份空间。
	part, err := firstFilePart(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "请求必须是 multipart/form-data")
		return
	}
	if part == nil {
		writeError(w, http.StatusBadRequest, `缺少 file 字段（multipart 表单里要有一个带文件名的 file）`)
		return
	}
	defer part.Close()

	if err := os.MkdirAll(s.filesDir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "创建附件目录失败")
		return
	}

	// 已用量必须在落地临时文件之前取：临时文件就在同一个目录里，
	// 建完再扫会把这次上传自己算进去，导致小配额永远传不进第一个文件。
	// 图片目录一起算：只盯附件会让图片变成绕过配额的旁路。
	used, err := storageUsage(s.filesDir, s.mediaDir)
	if err != nil {
		// 扫不出来就不能拍成 0，否则配额形同虚设。宁可这次失败。
		writeError(w, http.StatusInternalServerError, "统计存储用量失败")
		return
	}

	tmp, err := os.CreateTemp(s.filesDir, "upload-*")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "写入失败")
		return
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpPath)
	}

	hasher := sha256.New()
	// 多读 1 字节用来判断是否超限，避免把恰好等于上限的文件误判。
	written, err := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(part, s.maxFile+1))
	if err != nil {
		cleanup()
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge,
				fmt.Sprintf("文件超过 %d MB 上限", s.maxFile>>20))
			return
		}
		writeError(w, http.StatusInternalServerError, "写入失败")
		return
	}
	if written > s.maxFile {
		cleanup()
		writeError(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("文件超过 %d MB 上限", s.maxFile>>20))
		return
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		writeError(w, http.StatusInternalServerError, "写入失败")
		return
	}

	if used+written > s.maxStorage {
		os.Remove(tmpPath)
		writeError(w, http.StatusInsufficientStorage,
			fmt.Sprintf("存储已用 %d MB，配额 %d MB（附件与图片合并计算）", used>>20, s.maxStorage>>20))
		return
	}

	sum := hex.EncodeToString(hasher.Sum(nil))
	dir := sum[:16]
	name := safeFileName(part.FileName())
	dest := filepath.Join(s.filesDir, dir, name)

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		os.Remove(tmpPath)
		writeError(w, http.StatusInternalServerError, "创建附件目录失败")
		return
	}
	if _, statErr := os.Stat(dest); statErr == nil {
		// 同名同内容的文件已经在了，直接丢掉临时文件。
		os.Remove(tmpPath)
	} else if err := os.Rename(tmpPath, dest); err != nil {
		os.Remove(tmpPath)
		writeError(w, http.StatusInternalServerError, "写入失败")
		return
	}

	writeJSON(w, http.StatusCreated, Attachment{
		Name:   name,
		URL:    s.absoluteURL(r, "/files/"+dir+"/"+url.PathEscape(name)),
		Size:   written,
		SHA256: sum,
		Mime:   part.Header.Get("Content-Type"),
	})
}

// firstFilePart 找到 multipart 里第一个带文件名的 file 字段，并把它留在流式状态。
// 找不到返回 (nil, nil)；请求本身不是 multipart 才返回错误。
func firstFilePart(r *http.Request) (*multipart.Part, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if p.FormName() == "file" && p.FileName() != "" {
			return p, nil
		}
		p.Close()
	}
}

// handleFileDownload 一律作为附件下载：不猜 Content-Type、不允许内联渲染。
// 用户可能上传 .html 或 .svg，如果按内容类型打开，就等于在我们的域名下执行了他们的页面。
func (s *Server) handleFileDownload(w http.ResponseWriter, r *http.Request) {
	dir := r.PathValue("hash")
	name := r.PathValue("name")
	if !hashDirPattern.MatchString(dir) || !isPlainName(name) {
		http.NotFound(w, r)
		return
	}

	full := filepath.Join(s.filesDir, dir, name)
	info, err := os.Stat(full)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", disposition(name))
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeFile(w, r, full)
}

// disposition 同时给 ASCII 兜底名和 RFC 5987 的 UTF-8 名，
// 中文文件名在旧客户端上也能落到一个可用名字。
func disposition(name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 128 && r >= 32 && !strings.ContainsRune("\"\\", r) {
			return r
		}
		return '_'
	}, name)
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii, rfc5987(name))
}

// rfc5987 按 RFC 5987 的 attr-char 白名单转义。
// 原来用 url.PathEscape，它按 path 段规则办事，会把 ' ( ) * 之类原样放出去，
// 这些字符落在 filename* 里属于非法取值，个别客户端会整条头解析失败。
func rfc5987(s string) string {
	const attrChar = "!#$&+-.^_`|~"
	var b strings.Builder
	b.Grow(len(s) * 3)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			strings.IndexByte(attrChar, c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteString(fmt.Sprintf("%%%02X", c))
		}
	}
	return b.String()
}

// safeFileName 只保留一个干净的基名：去路径、去控制字符、限长并保住扩展名。
func safeFileName(raw string) string {
	base := path.Base(strings.ReplaceAll(raw, `\`, "/"))
	base = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || strings.ContainsRune(badNameChars, r) {
			return -1
		}
		return r
	}, base)
	base = strings.TrimSpace(strings.Trim(base, " ."))
	if base == "" {
		return "file"
	}

	const maxRunes = 80
	runes := []rune(base)
	if len(runes) <= maxRunes {
		return base
	}
	ext := path.Ext(base)
	extRunes := []rune(ext)
	keep := maxRunes - len(extRunes)
	if keep < 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:keep]) + ext
}

func isPlainName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return false
	}
	for _, r := range name {
		if r < 32 || r == 127 || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

// dirSize 每次上传扫一遍。附件数量是几十级的，不值得为此维护一个计数文件。
func dirSize(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		total += info.Size()
		return nil
	})
	return total, err
}
