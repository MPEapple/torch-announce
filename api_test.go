package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	store, err := NewStore(filepath.Join(dir, "announcements.json"))
	if err != nil {
		t.Fatalf("建 store: %v", err)
	}
	signer, err := LoadOrCreateSigner(filepath.Join(dir, "signing.key"))
	if err != nil {
		t.Fatalf("建 signer: %v", err)
	}
	s := &Server{
		store:      store,
		signer:     signer,
		token:      "test-token",
		mediaDir:   filepath.Join(dir, "media"),
		filesDir:   filepath.Join(dir, "files"),
		maxFile:    4 << 20,
		maxStorage: 32 << 20,
		now:        time.Now,
	}
	return s, s.routes()
}

func call(t *testing.T, h http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, bytes.NewBufferString(body))
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// decodeFeed 按客户端的做法验签：解码 payload 原始字节 → 验签 → 再解析。
func (s *Server) decodeFeed(t *testing.T, raw []byte) []Item {
	t.Helper()
	var f Feed
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("解析 feed: %v", err)
	}
	payload, err := base64.StdEncoding.DecodeString(f.Payload)
	if err != nil {
		t.Fatalf("payload 不是 base64: %v", err)
	}
	sig, err := base64.StdEncoding.DecodeString(f.Sig)
	if err != nil {
		t.Fatalf("sig 不是 base64: %v", err)
	}
	digest := sha256.Sum256(payload)
	if !ecdsa.VerifyASN1(s.signer.Public(), digest[:], sig) {
		t.Fatal("feed 验签失败")
	}
	var p Payload
	if err := json.Unmarshal(payload, &p); err != nil {
		t.Fatalf("payload 解析: %v", err)
	}
	return p.Items
}

func TestAdminAuth(t *testing.T) {
	_, h := newTestServer(t)
	if got := call(t, h, "GET", "/admin/api/announcements", "", "").Code; got != http.StatusUnauthorized {
		t.Errorf("无令牌 = %d，期望 401", got)
	}
	if got := call(t, h, "GET", "/admin/api/announcements", "", "wrong").Code; got != http.StatusUnauthorized {
		t.Errorf("错令牌 = %d，期望 401", got)
	}
	if got := call(t, h, "GET", "/admin/api/announcements", "", "test-token").Code; got != http.StatusOK {
		t.Errorf("正确令牌 = %d，期望 200", got)
	}
}

func TestCRUDAndFeed(t *testing.T) {
	s, h := newTestServer(t)

	body := `{"title":"维护通知","body":"今晚 23:00 停机","level":"warning","published":true,"dismissible":true}`
	w := call(t, h, "POST", "/admin/api/announcements", body, "test-token")
	if w.Code != http.StatusCreated {
		t.Fatalf("创建 = %d %s", w.Code, w.Body)
	}
	var created Announcement
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.CreatedAt.IsZero() {
		t.Fatal("创建后缺少 ID 或创建时间")
	}

	w = call(t, h, "GET", "/v1/feed?launcher=1.4.2", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("feed = %d", w.Code)
	}
	etag := w.Header().Get("ETag")
	if etag == "" {
		t.Fatal("缺少 ETag")
	}
	if items := s.decodeFeed(t, w.Body.Bytes()); len(items) != 1 || items[0].Title != "维护通知" {
		t.Fatalf("feed 内容不对: %+v", items)
	}

	// 带同样的 ETag 应当返回 304，不重复下正文。
	r := httptest.NewRequest("GET", "/v1/feed?launcher=1.4.2", nil)
	r.Header.Set("If-None-Match", etag)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("条件请求 = %d，期望 304", rec.Code)
	}

	upd := `{"title":"改好了","body":"已恢复","level":"info","published":true}`
	w = call(t, h, "PUT", "/admin/api/announcements/"+created.ID, upd, "test-token")
	if w.Code != http.StatusOK {
		t.Fatalf("更新 = %d %s", w.Code, w.Body)
	}
	var updated Announcement
	_ = json.Unmarshal(w.Body.Bytes(), &updated)
	if updated.Title != "改好了" || !updated.CreatedAt.Equal(created.CreatedAt) {
		t.Fatalf("更新结果不对: %+v", updated)
	}

	if w = call(t, h, "DELETE", "/admin/api/announcements/"+created.ID, "", "test-token"); w.Code != http.StatusNoContent {
		t.Fatalf("删除 = %d", w.Code)
	}
	if items := s.decodeFeed(t, call(t, h, "GET", "/v1/feed", "", "").Body.Bytes()); len(items) != 0 {
		t.Fatalf("删除后仍可见: %+v", items)
	}
}

func TestRejectsUnknownField(t *testing.T) {
	_, h := newTestServer(t)
	body := `{"title":"t","body":"b","level":"info","oops":1}`
	if got := call(t, h, "POST", "/admin/api/announcements", body, "test-token").Code; got != http.StatusBadRequest {
		t.Errorf("未知字段 = %d，期望 400", got)
	}
}

func TestSignatureVerifies(t *testing.T) {
	dir := t.TempDir()
	signer, err := LoadOrCreateSigner(filepath.Join(dir, "k"))
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadOrCreateSigner(filepath.Join(dir, "k"))
	if err != nil {
		t.Fatal(err)
	}
	if signer.PublicKey() != reloaded.PublicKey() {
		t.Fatal("重载后公钥变了")
	}

	msg := []byte(`{"v":1,"items":[]}`)
	sig, err := base64.StdEncoding.DecodeString(signer.Sign(msg))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(msg)
	if !ecdsa.VerifyASN1(signer.Public(), digest[:], sig) {
		t.Fatal("签名验证失败")
	}
	other := sha256.Sum256(append(msg, ' '))
	if ecdsa.VerifyASN1(signer.Public(), other[:], sig) {
		t.Fatal("被改过的内容竟然验签通过")
	}
}

func TestStoreRejectsInvalid(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "a.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(Announcement{Title: "", Body: "b"}); err == nil {
		t.Fatal("空标题应当被拒绝")
	}
	if _, err := store.Update("missing", func(*Announcement) {}); err != errNotFound {
		t.Fatalf("更新不存在的公告应返回 errNotFound，实际 %v", err)
	}
}

func TestAdminPage(t *testing.T) {
	_, h := newTestServer(t)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/admin/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("管理页 = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "公告管理") {
		t.Error("管理页内容不对")
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/admin/nope.js", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("缺失文件 = %d，期望 404", rec.Code)
	}
}
