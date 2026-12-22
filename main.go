package main

import (
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

//go:embed web
var webFS embed.FS

type Server struct {
	store      *Store
	signer     *Signer
	token      string
	baseURL    string
	mediaDir   string
	filesDir   string
	now        func() time.Time
	maxFile    int64
	maxStorage int64
}

func main() {
	dataDir := envOr("DATA_DIR", "data")

	store, err := NewStore(filepath.Join(dataDir, "announcements.json"))
	if err != nil {
		log.Fatalf("加载公告失败: %v", err)
	}
	signer, err := LoadOrCreateSigner(filepath.Join(dataDir, "signing.key"))
	if err != nil {
		log.Fatalf("加载签名密钥失败: %v", err)
	}
	token, err := loadToken(filepath.Join(dataDir, "admin-token"))
	if err != nil {
		log.Fatalf("加载管理令牌失败: %v", err)
	}

	s := &Server{
		store:      store,
		signer:     signer,
		token:      token,
		baseURL:    strings.TrimRight(strings.TrimSpace(os.Getenv("BASE_URL")), "/"),
		mediaDir:   filepath.Join(dataDir, "media"),
		filesDir:   filepath.Join(dataDir, "files"),
		now:        time.Now,
		maxFile:    int64(envInt("MAX_FILE_MB", 100)) << 20,
		maxStorage: int64(envInt("MAX_STORE_MB", 2048)) << 20,
	}

	addr := envOr("ADDR", ":8080")
	// WriteTimeout 从读完请求头开始计时，把读 body 的时间也算进去。
	// 附件默认放到 100 MB，慢速上行（1 Mbps 约 800 秒）远超 30 秒，
	// 设 30 秒会让大文件传到一半被静默掐断，所以这里放到 10 分钟。
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Minute,
		WriteTimeout:      10 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	log.Printf("torch-announce 监听 %s，管理端 /admin/，公钥 %s", addr, signer.PublicKey())
	log.Fatal(srv.ListenAndServe())
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/feed", s.handleFeed)
	mux.HandleFunc("GET /v1/pubkey", s.handlePubkey)
	// 路径不带 .html 后缀：ServeMux 的通配符必须占满整段，写 {id}.html 会直接 panic。
	// 返回的是 text/html，WebView 按 Content-Type 渲染，后缀没有意义。
	mux.HandleFunc("GET /v1/posts/{id}", s.handlePostPage)
	mux.HandleFunc("GET /media/{name}", s.handleMediaFile)
	mux.HandleFunc("GET /files/{hash}/{name}", s.handleFileDownload)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeText(w, http.StatusOK, "ok")
	})

	mux.HandleFunc("GET /admin/api/announcements", s.guard(s.handleList))
	mux.HandleFunc("POST /admin/api/announcements", s.guard(s.handleCreate))
	mux.HandleFunc("PUT /admin/api/announcements/{id}", s.guard(s.handleUpdate))
	mux.HandleFunc("DELETE /admin/api/announcements/{id}", s.guard(s.handleDelete))
	mux.HandleFunc("POST /admin/api/preview", s.guard(s.handlePreview))
	mux.HandleFunc("POST /admin/api/media", s.guard(s.handleUpload))
	mux.HandleFunc("POST /admin/api/files", s.guard(s.handleFileUpload))
	mux.Handle("GET /admin/", adminPage())
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/admin/", http.StatusFound)
	})
	return mux
}

func (s *Server) handleFeed(w http.ResponseWriter, r *http.Request) {
	q := Query{
		Launcher: r.URL.Query().Get("launcher"),
		Mc:       r.URL.Query().Get("mc"),
		Channel:  r.URL.Query().Get("channel"),
	}

	visible := Filter(s.store.List(), q, s.now())
	items := make([]Item, 0, len(visible))
	for _, a := range visible {
		items = append(items, toItem(a))
	}

	raw, err := json.Marshal(Payload{V: 1, Items: items})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "序列化失败")
		return
	}

	sum := sha256.Sum256(raw)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)
	// 不能给 max-age：critical 公告要求立刻弹窗，缓存 5 分钟等于延迟 5 分钟。
	// no-cache 允许存但每次必须回源校验，有 ETag 兜底，未变时只花一个 304。
	w.Header().Set("Cache-Control", "no-cache")
	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	writeJSON(w, http.StatusOK, Feed{
		Payload: base64.StdEncoding.EncodeToString(raw),
		Sig:     s.signer.Sign(raw),
	})
}

func (s *Server) handlePubkey(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"alg": s.signer.Algorithm(),
		"key": s.signer.PublicKey(),
	})
}

// guard 用 Bearer 令牌保护管理接口；比对前先比长度，避免明显的时间侧信道。
func (s *Server) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.adminRequest(r) {
			writeError(w, http.StatusUnauthorized, "令牌无效")
			return
		}
		next(w, r)
	}
}

// bearer 取出 Bearer 令牌。按 RFC 7235 方案名大小写不敏感，
// 写 "bearer xxx" 的客户端/脚本不该被无理由拒掉。
func bearer(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) < 7 || !strings.EqualFold(h[:7], "bearer ") {
		return ""
	}
	return strings.TrimSpace(h[7:])
}

// adminRequest 判断这次请求是否带上了正确的管理令牌。
// 详情页复用它放行草稿预览，其余公开接口一律不认。
func (s *Server) adminRequest(r *http.Request) bool {
	got := bearer(r)
	return got != "" && len(got) == len(s.token) && equalConstantTime(got, s.token)
}

// equalConstantTime 要求两者等长，逐字节累积差异，不提前返回。
func equalConstantTime(a, b string) bool {
	var diff byte
	for i := 0; i < len(a); i++ {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

// loadToken 优先用环境变量，其次复用已生成的文件，都没有就建一个。
func loadToken(path string) (string, error) {
	if v := os.Getenv("TORCH_ANNOUNCE_TOKEN"); v != "" {
		return v, nil
	}
	if raw, err := os.ReadFile(path); err == nil {
		if v := strings.TrimSpace(string(raw)); v != "" {
			return v, nil
		}
	}
	// 不用 base64：方便用户从日志里直接复制粘贴。
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		return "", err
	}
	log.Printf("已生成管理令牌，保存在 %s", path)
	return token, nil
}

// adminPage 直接把内嵌文件读出来返回。
// 不用 http.FileServerFS：它会把 /index.html 再 301 到 /，与管理端前缀叠加后容易绕圈。
func adminPage() http.Handler {
	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatalf("内嵌页面缺失: %v", err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.Trim(strings.TrimPrefix(r.URL.Path, "/admin"), "/")
		if name == "" {
			name = "index.html"
		}
		// 管理页是操作界面，升级后必须立刻生效，缓存住了会让人对着旧界面调新接口。
		w.Header().Set("Cache-Control", "no-store")
		if strings.Contains(name, "..") {
			http.NotFound(w, r)
			return
		}
		data, err := fs.ReadFile(sub, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		// 认不出扩展名时给 octet-stream，别让浏览器按内容嗅探。
		if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
			w.Header().Set("Content-Type", ct)
		} else {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})
}

// absoluteURL 把站内相对路径补成客户端能直接用的地址。三种模式：
// 空 = 原样返回相对路径，由客户端自己拼；auto = 跟着当次请求推断
// （云应用装完才知道分到什么域名）；其它 = 当成固定前缀。
func (s *Server) absoluteURL(r *http.Request, rel string) string {
	switch s.baseURL {
	case "auto":
		scheme := r.Header.Get("X-Forwarded-Proto")
		if scheme == "" {
			scheme = "https"
		}
		return scheme + "://" + r.Host + rel
	case "":
		return rel
	default:
		return strings.TrimRight(s.baseURL, "/") + rel
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("响应写入失败: %v", err)
	}
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func writeText(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(body))
}

func envInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
