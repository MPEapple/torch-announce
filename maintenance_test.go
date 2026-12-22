package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 配额必须把图片目录一起算：只盯附件的话，图片就是绕过上限的旁路。
func TestStorageUsageCountsBothDirs(t *testing.T) {
	s, _ := newTestServer(t)
	if err := os.MkdirAll(s.mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(s.filesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(s.mediaDir, "aaa.png"), bytes.Repeat([]byte("a"), 100), 0o644)
	os.WriteFile(filepath.Join(s.filesDir, "b.bin"), bytes.Repeat([]byte("b"), 250), 0o644)

	got, err := storageUsage(s.mediaDir, s.filesDir)
	if err != nil {
		t.Fatalf("统计用量: %v", err)
	}
	if got != 350 {
		t.Fatalf("用量 = %d，期望 350", got)
	}
}

// 强杀留下的临时文件要能清掉，正在传的和正常文件不能碰。
func TestCleanStaleTemps(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "upload-stale")
	fresh := filepath.Join(dir, "upload-fresh")
	keep := filepath.Join(dir, "abc.png")
	for _, p := range []string{old, fresh, keep} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	twoHoursAgo := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(old, twoHoursAgo, twoHoursAgo); err != nil {
		t.Fatal(err)
	}

	if n := cleanStaleTemps(dir, time.Hour, time.Now()); n != 1 {
		t.Fatalf("清理数量 = %d，期望 1", n)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("过期临时文件还在")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("刚写的临时文件被误删")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("正常文件被误删")
	}
}

// 图片也要吃同一份配额。
func TestMediaCountsTowardQuota(t *testing.T) {
	s, h := newTestServer(t)
	s.maxStorage = 1500

	gif := append([]byte("GIF89a"), bytes.Repeat([]byte{0}, 1000)...)
	if w := uploadTo(t, h, "/admin/api/media", "a.gif", gif, "test-token"); w.Code != 201 {
		t.Fatalf("第一张应成功，实际 %d: %s", w.Code, w.Body.String())
	}
	gif2 := append([]byte("GIF89a"), bytes.Repeat([]byte{1}, 1000)...)
	w := uploadTo(t, h, "/admin/api/media", "b.gif", gif2, "test-token")
	if w.Code != 507 {
		t.Fatalf("超出配额应 507，实际 %d: %s", w.Code, w.Body.String())
	}
}

// 孤立文件只报告不删除；删除必须显式 confirm=1。
func TestOrphansListAndCleanup(t *testing.T) {
	_, h := newTestServer(t)

	used := uploadTo(t, h, "/admin/api/files", "keep.txt", []byte("keep me"), "test-token")
	if used.Code != 201 {
		t.Fatalf("上传失败 %d", used.Code)
	}
	var kept Attachment
	json.Unmarshal(used.Body.Bytes(), &kept)

	orphan := uploadTo(t, h, "/admin/api/files", "gone.txt", []byte("nobody wants me"), "test-token")
	var gone Attachment
	json.Unmarshal(orphan.Body.Bytes(), &gone)

	body, _ := json.Marshal(Announcement{
		Title: "有引用", Body: "看附件", Format: "plain", Level: "info",
		Published: true, Attachments: []Attachment{kept},
	})
	if w := call(t, h, "POST", "/admin/api/announcements", string(body), "test-token"); w.Code != 201 {
		t.Fatalf("建公告 = %d %s", w.Code, w.Body.String())
	}

	list := call(t, h, "GET", "/admin/api/orphans", "", "test-token")
	if list.Code != 200 {
		t.Fatalf("列孤立文件 = %d", list.Code)
	}
	var report struct {
		Count int          `json:"count"`
		Files []orphanFile `json:"files"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Count != 1 || report.Files[0].URL != gone.URL {
		t.Fatalf("孤立文件列表不对: %+v", report)
	}

	if w := call(t, h, "DELETE", "/admin/api/orphans", "", "test-token"); w.Code != 400 {
		t.Fatalf("没带 confirm 就删 = %d，期望 400", w.Code)
	}
	if w := call(t, h, "GET", gone.URL, "", ""); w.Code != 200 {
		t.Fatal("没确认就把文件删了")
	}

	w := call(t, h, "DELETE", "/admin/api/orphans?confirm=1", "", "test-token")
	if w.Code != 200 {
		t.Fatalf("清理 = %d %s", w.Code, w.Body.String())
	}
	var out struct {
		Deleted int `json:"deleted"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if out.Deleted != 1 {
		t.Fatalf("删除数量 = %d，期望 1", out.Deleted)
	}
	if code := call(t, h, "GET", gone.URL, "", "").Code; code != 404 {
		t.Fatalf("孤立文件应已删除，实际 %d", code)
	}
	if code := call(t, h, "GET", kept.URL, "", "").Code; code != 200 {
		t.Fatalf("被引用的文件被误删，实际 %d", code)
	}
}

// 只在正文里写了链接、没填 attachments 的附件，绝不能被当成孤儿。
func TestOrphanRespectsBodyLinks(t *testing.T) {
	_, h := newTestServer(t)
	up := uploadTo(t, h, "/admin/api/files", "manual.txt", []byte("body only"), "test-token")
	var att Attachment
	json.Unmarshal(up.Body.Bytes(), &att)

	payload, _ := json.Marshal(Announcement{
		Title: "正文引用", Body: "下载：" + att.URL, Format: "plain", Level: "info", Published: true,
	})
	if w := call(t, h, "POST", "/admin/api/announcements", string(payload), "test-token"); w.Code != 201 {
		t.Fatalf("建公告 = %d %s", w.Code, w.Body.String())
	}

	var report struct {
		Count int `json:"count"`
	}
	json.Unmarshal(call(t, h, "GET", "/admin/api/orphans", "", "test-token").Body.Bytes(), &report)
	if report.Count != 0 {
		t.Fatalf("正文里引用过的附件被判成孤儿: %d 个", report.Count)
	}
}

// 连续猜错令牌会被限速，且限速后连正确令牌也进不来（只能等窗口过去）。
func TestAuthFailureRateLimit(t *testing.T) {
	_, h := newTestServer(t)
	for i := 0; i < maxAuthFails; i++ {
		if code := call(t, h, "GET", "/admin/api/announcements", "", "wrong").Code; code != 401 {
			t.Fatalf("第 %d 次错误令牌 = %d，期望 401", i+1, code)
		}
	}
	w := call(t, h, "GET", "/admin/api/announcements", "", "wrong")
	if w.Code != 429 {
		t.Fatalf("超限 = %d，期望 429", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("429 应带 Retry-After")
	}
	if code := call(t, h, "GET", "/admin/api/announcements", "", "test-token").Code; code != 429 {
		t.Fatalf("限速期间正确令牌 = %d，期望 429", code)
	}
}

// 公钥恒定，应当允许客户端长缓存。
func TestPubkeyCacheHeader(t *testing.T) {
	_, h := newTestServer(t)
	w := call(t, h, "GET", "/v1/pubkey", "", "")
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "max-age") {
		t.Fatalf("Cache-Control = %q，期望带 max-age", cc)
	}
}

// 公网直连时不能相信 X-Forwarded-For，否则限速可被伪造头绕过。
func TestClientIPProxyTrust(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "203.0.113.9:5555"
	r.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := clientIP(r); got != "203.0.113.9" {
		t.Fatalf("公网直连取到 %q，应忽略伪造头", got)
	}
	r.RemoteAddr = "127.0.0.1:5555"
	if got := clientIP(r); got != "1.2.3.4" {
		t.Fatalf("本机代理后面应取到 1.2.3.4，实际 %q", got)
	}
	r.RemoteAddr = "172.18.0.2:5555"
	r.Header.Set("X-Forwarded-For", "")
	if got := clientIP(r); got != "172.18.0.2" {
		t.Fatalf("没有转发头时应取直连方，实际 %q", got)
	}
}
