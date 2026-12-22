package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func uploadTo(t *testing.T, h http.Handler, path, name string, content []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	mw.Close()

	req := httptest.NewRequest("POST", path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// 任意二进制都要能上传：这里用含 0x00 和非 UTF-8 字节的假 zip。
var fakeZip = append([]byte("PK\x03\x04"), bytes.Repeat([]byte{0x00, 0xff, 0x80, 0x1b}, 512)...)

func TestFileUploadAnyFormat(t *testing.T) {
	_, h := newTestServer(t)

	w := uploadTo(t, h, "/admin/api/files", "整合包 v2.zip", fakeZip, "test-token")
	if w.Code != http.StatusCreated {
		t.Fatalf("上传返回 %d: %s", w.Code, w.Body.String())
	}

	var got Attachment
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析返回: %v", err)
	}
	if got.Size != int64(len(fakeZip)) {
		t.Fatalf("size = %d, 期望 %d", got.Size, len(fakeZip))
	}
	sum := sha256.Sum256(fakeZip)
	if got.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("sha256 不对: %s", got.SHA256)
	}
	if !strings.HasPrefix(got.URL, "/files/") {
		t.Fatalf("url = %q", got.URL)
	}
	if got.Name != "整合包 v2.zip" {
		t.Fatalf("文件名没保住: %q", got.Name)
	}

	// 下回来必须字节一致。
	d := call(t, h, "GET", got.URL, "", "")
	if d.Code != http.StatusOK {
		t.Fatalf("下载返回 %d", d.Code)
	}
	if !bytes.Equal(d.Body.Bytes(), fakeZip) {
		t.Fatal("下载内容和上传不一致")
	}
	if ct := d.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("Content-Type = %q，应为 octet-stream", ct)
	}
	cd := d.Header().Get("Content-Disposition")
	if !strings.HasPrefix(cd, "attachment;") {
		t.Fatalf("必须强制下载，实际 %q", cd)
	}
	if !strings.Contains(cd, "filename*=UTF-8''") {
		t.Fatalf("缺少 RFC 5987 文件名: %q", cd)
	}
	if d.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("缺少 nosniff")
	}
}

// 上传一个 .html 然后访问，它只能被当成二进制下载，绝不能在站内被渲染。
func TestFileHTMLNeverInline(t *testing.T) {
	_, h := newTestServer(t)
	evil := []byte(`<script>alert(document.cookie)</script>`)

	w := uploadTo(t, h, "/admin/api/files", "notice.html", evil, "test-token")
	if w.Code != http.StatusCreated {
		t.Fatalf("上传返回 %d", w.Code)
	}
	var got Attachment
	json.Unmarshal(w.Body.Bytes(), &got)

	d := call(t, h, "GET", got.URL, "", "")
	if d.Code != http.StatusOK {
		t.Fatalf("下载返回 %d", d.Code)
	}
	if ct := d.Header().Get("Content-Type"); strings.Contains(ct, "html") {
		t.Fatalf("HTML 被当成网页返回了: %q", ct)
	}
	if !strings.HasPrefix(d.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatal("HTML 必须强制下载")
	}
}

func TestFileTooLarge(t *testing.T) {
	s, h := newTestServer(t)
	s.maxFile = 1024

	w := uploadTo(t, h, "/admin/api/files", "big.bin", bytes.Repeat([]byte("x"), 4096), "test-token")
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限应返回 413，实际 %d: %s", w.Code, w.Body.String())
	}

	// 恰好等于上限要能过。
	w = uploadTo(t, h, "/admin/api/files", "edge.bin", bytes.Repeat([]byte("y"), 1024), "test-token")
	if w.Code != http.StatusCreated {
		t.Fatalf("刚好等于上限应通过，实际 %d: %s", w.Code, w.Body.String())
	}
}

func TestFileStorageQuota(t *testing.T) {
	s, h := newTestServer(t)
	s.maxFile = 2048
	s.maxStorage = 3000

	if w := uploadTo(t, h, "/admin/api/files", "a.bin", bytes.Repeat([]byte("a"), 2000), "test-token"); w.Code != http.StatusCreated {
		t.Fatalf("第一次上传应成功，实际 %d", w.Code)
	}
	if w := uploadTo(t, h, "/admin/api/files", "b.bin", bytes.Repeat([]byte("b"), 2000), "test-token"); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("超出总配额应返回 507，实际 %d: %s", w.Code, w.Body.String())
	}
}

// 同一个文件传两次不该占两份空间。
func TestFileDedupe(t *testing.T) {
	_, h := newTestServer(t)
	content := []byte("same content")

	first := uploadTo(t, h, "/admin/api/files", "x.txt", content, "test-token")
	second := uploadTo(t, h, "/admin/api/files", "x.txt", content, "test-token")
	if first.Code != 201 || second.Code != 201 {
		t.Fatalf("两次都应成功: %d / %d", first.Code, second.Code)
	}
	var a, b Attachment
	json.Unmarshal(first.Body.Bytes(), &a)
	json.Unmarshal(second.Body.Bytes(), &b)
	if a.URL != b.URL {
		t.Fatalf("同一内容应落在同一地址: %q vs %q", a.URL, b.URL)
	}
}

func TestFileDownloadRejectsBadPath(t *testing.T) {
	_, h := newTestServer(t)
	for _, p := range []string{
		"/files/zzzzzzzzzzzzzzzz/a.txt", // 非十六进制目录
		"/files/0123456789abcdef/",      // 缺文件名
		"/files/0123456789abcdef/a%2Fb", // 路径穿越
	} {
		if w := call(t, h, "GET", p, "", ""); w.Code != http.StatusNotFound {
			t.Fatalf("%s 应 404，实际 %d", p, w.Code)
		}
	}
}

func TestServeFilesNeedToken(t *testing.T) {
	_, h := newTestServer(t)
	w := uploadTo(t, h, "/admin/api/files", "x.txt", []byte("hi"), "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("无令牌上传应为 401，实际 %d", w.Code)
	}
}

func TestSafeFileName(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd": "passwd",
		`C:\windows\a.dll`: "a.dll",
		"a<b>c:d|e?.zip":   "abcde.zip",
		"   .hidden  ":     "hidden",
		"":                 "file",
		"..":               "file",
		"名字 带空格 的.zip":     "名字 带空格 的.zip",
	}
	for in, want := range cases {
		if got := safeFileName(in); got != want {
			t.Fatalf("safeFileName(%q) = %q, 期望 %q", in, got, want)
		}
	}

	long := strings.Repeat("名", 200) + ".zip"
	got := safeFileName(long)
	if len([]rune(got)) > 80 {
		t.Fatalf("超长名没截断: %d 字符", len([]rune(got)))
	}
	if !strings.HasSuffix(got, ".zip") {
		t.Fatalf("截断后丢了扩展名: %q", got)
	}
}

// 公告里挂附件：正文引用 + attachments 字段都要能落到 feed 和详情页。
func TestAnnouncementWithAttachments(t *testing.T) {
	s, h := newTestServer(t)

	up := uploadTo(t, h, "/admin/api/files", "启动参数示例.txt", []byte("JAVA_OPTS=-Xmx4G"), "test-token")
	if up.Code != http.StatusCreated {
		t.Fatalf("上传失败 %d", up.Code)
	}
	var att Attachment
	json.Unmarshal(up.Body.Bytes(), &att)

	body := "新版需要更大的内存。\n\n参考附件：[启动参数示例](" + att.URL + ")\n"
	payload, _ := json.Marshal(Announcement{
		Title:       "内存调整",
		Body:        body,
		Format:      "markdown",
		Level:       "warning",
		Published:   true,
		Dismissible: true,
		Attachments: []Attachment{att},
	})
	req := httptest.NewRequest("POST", "/admin/api/announcements", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("建公告返回 %d: %s", w.Code, w.Body.String())
	}

	feed := s.decodeFeed(t, call(t, h, "GET", "/v1/feed", "", "").Body.Bytes())
	if len(feed) != 1 {
		t.Fatalf("feed 条数 %d", len(feed))
	}
	if len(feed[0].Attachments) != 1 || feed[0].Attachments[0].URL != att.URL {
		t.Fatalf("feed 里没带附件: %+v", feed[0].Attachments)
	}

	// 详情页要把附件列成下载链接。
	page := call(t, h, "GET", "/v1/posts/"+feed[0].ID, "", "")
	if page.Code != http.StatusOK {
		t.Fatalf("详情页返回 %d", page.Code)
	}
	html := page.Body.String()
	if !strings.Contains(html, att.URL) || !strings.Contains(html, `class="file"`) {
		t.Fatal("详情页没渲染下载入口")
	}
}

func TestAttachmentValidation(t *testing.T) {
	_, h := newTestServer(t)

	// 缺文件名
	bad, _ := json.Marshal(Announcement{
		Title: "x", Body: "y", Format: "plain", Level: "info",
		Attachments: []Attachment{{URL: "/files/0123456789abcdef/a.txt"}},
	})
	req := httptest.NewRequest("POST", "/admin/api/announcements", bytes.NewReader(bad))
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("缺文件名应 400，实际 %d", w.Code)
	}

	// 数量超限
	many := make([]Attachment, 0, maxAttachments+1)
	for i := 0; i <= maxAttachments; i++ {
		many = append(many, Attachment{Name: "a", URL: "/files/0123456789abcdef/a"})
	}
	tooMany, _ := json.Marshal(Announcement{Title: "x", Body: "y", Format: "plain", Level: "info", Attachments: many})
	req = httptest.NewRequest("POST", "/admin/api/announcements", bytes.NewReader(tooMany))
	req.Header.Set("Authorization", "Bearer test-token")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("超过 %d 个附件应 400，实际 %d", maxAttachments, w.Code)
	}
}
