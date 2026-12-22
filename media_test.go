package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 1×1 透明 PNG，够用来验证魔数识别和静态分发。
const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="

func upload(t *testing.T, h http.Handler, name string, content []byte, token string) *httptest.ResponseRecorder {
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

	req := httptest.NewRequest("POST", "/admin/api/media", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestUploadAndServe(t *testing.T) {
	_, h := newTestServer(t)

	png, err := base64.StdEncoding.DecodeString(tinyPNG)
	if err != nil {
		t.Fatal(err)
	}

	w := upload(t, h, "a.png", png, "test-token")
	if w.Code != http.StatusCreated {
		t.Fatalf("上传 = %d %s", w.Code, w.Body)
	}
	var resp struct {
		URL  string `json:"url"`
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(resp.URL, "/media/") || resp.Kind != "png" {
		t.Fatalf("返回不对: %+v", resp)
	}

	// 同一份内容重复上传应落到同一个名字。
	again := upload(t, h, "b.png", png, "test-token")
	var resp2 struct{ URL string }
	_ = json.Unmarshal(again.Body.Bytes(), &resp2)
	if resp2.URL != resp.URL {
		t.Errorf("相同内容产生了两个地址: %s / %s", resp.URL, resp2.URL)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", resp.URL, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("读取媒体 = %d", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Errorf("缺少长缓存头: %q", got)
	}
	if rec.Body.Len() != len(png) {
		t.Errorf("文件长度不符: %d != %d", rec.Body.Len(), len(png))
	}
}

func TestUploadRejects(t *testing.T) {
	_, h := newTestServer(t)

	if got := upload(t, h, "a.txt", []byte("hello world"), "test-token").Code; got != http.StatusUnsupportedMediaType {
		t.Errorf("纯文本 = %d，期望 415", got)
	}
	if got := upload(t, h, "a.png", []byte("<svg onload=alert(1)>"), "test-token").Code; got != http.StatusUnsupportedMediaType {
		t.Errorf("伪装成 png 的 svg = %d，期望 415", got)
	}
	if got := upload(t, h, "a.png", []byte("x"), "").Code; got != http.StatusUnauthorized {
		t.Errorf("无令牌 = %d，期望 401", got)
	}
}

func TestMediaPathTraversal(t *testing.T) {
	_, h := newTestServer(t)
	for _, p := range []string{"/media/../signing.key", "/media/..%2Fsigning.key", "/media/x.png", "/media/ABCDEF0123456789.png"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		// ServeMux 会先把 ../ 规整成 301，跳到 /signing.key 后由路由兜底 404，
		// 所以这里只关心"没有把文件吐出去"。
		if rec.Code == http.StatusOK {
			t.Errorf("%s 被直接放行", p)
		}
		if strings.Contains(rec.Body.String(), "PRIVATE KEY") {
			t.Errorf("%s 疑似吐出了密钥文件", p)
		}
	}
}

func TestPreviewRendering(t *testing.T) {
	_, h := newTestServer(t)

	body := `{"format":"markdown","body":"## 标题\n\n**加粗** 和 ` + "`code`" + `"}`
	req := httptest.NewRequest("POST", "/admin/api/preview", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("预览 = %d %s", rec.Code, rec.Body)
	}
	out := rec.Body.String()
	for _, want := range []string{"<h2", "<strong>", "<code>"} {
		if !strings.Contains(out, want) {
			t.Errorf("预览缺少 %s: %s", want, out)
		}
	}

	// 裸 HTML 必须被转义，否则等于给公告开了个注入口。
	body = `{"format":"markdown","body":"<script>alert(1)</script>"}`
	req = httptest.NewRequest("POST", "/admin/api/preview", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "<script>") {
		t.Error("原始 script 标签没有被转义")
	}
}

func TestPlainTextKeepsNewlines(t *testing.T) {
	_, h := newTestServer(t)
	body := `{"format":"plain","body":"第一行\n第二行 <b>不该生效</b>"}`
	req := httptest.NewRequest("POST", "/admin/api/preview", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	out := rec.Body.String()
	if !strings.Contains(out, "<br>") {
		t.Errorf("纯文本没有保留换行: %s", out)
	}
	if strings.Contains(out, "<b>") {
		t.Errorf("纯文本里的标签应当被转义: %s", out)
	}
}

func TestPostPage(t *testing.T) {
	_, h := newTestServer(t)

	created := call(t, h, "POST", "/admin/api/announcements",
		`{"title":"图文公告","body":"看图","format":"markdown","level":"warning","published":true,
		  "media":[{"url":"/media/abcdef0123456789.png","alt":"截图"}],
		  "doc_url":"https://example.com/doc","doc_title":"完整说明"}`, "test-token")
	if created.Code != http.StatusCreated {
		t.Fatalf("创建 = %d %s", created.Code, created.Body)
	}
	var a Announcement
	_ = json.Unmarshal(created.Body.Bytes(), &a)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/posts/"+a.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("页面 = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q", ct)
	}
	out := rec.Body.String()
	if !strings.Contains(out, "图文公告") || !strings.Contains(out, "/media/abcdef0123456789.png") {
		t.Errorf("页面内容不全: %s", out)
	}
}

func TestFeedCarriesMediaAndFormat(t *testing.T) {
	s, h := newTestServer(t)
	call(t, h, "POST", "/admin/api/announcements",
		`{"title":"t","body":"![](/media/abcdef0123456789.gif)","format":"markdown","published":true,
		  "media":[{"url":"/media/abcdef0123456789.gif","kind":"gif"}]}`, "test-token")

	items := s.decodeFeed(t, call(t, h, "GET", "/v1/feed", "", "").Body.Bytes())
	if len(items) != 1 {
		t.Fatalf("feed 条数 = %d", len(items))
	}
	if items[0].Format != FormatMarkdown || len(items[0].Media) != 1 || items[0].Media[0].Kind != "gif" {
		t.Fatalf("feed 没带上格式或媒体: %+v", items[0])
	}
}

func TestAbsoluteURL(t *testing.T) {
	req := httptest.NewRequest("POST", "/admin/api/media", nil)
	req.Host = "announce.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")

	s := &Server{baseURL: "auto"}
	if got := s.absoluteURL(req, "/media/abc.png"); got != "https://announce.example.com/media/abc.png" {
		t.Errorf("auto 模式 = %q", got)
	}

	s = &Server{baseURL: ""}
	if got := s.absoluteURL(req, "/media/abc.png"); got != "/media/abc.png" {
		t.Errorf("默认应为相对路径，实际 %q", got)
	}

	s = &Server{baseURL: "https://cdn.example.com/"}
	if got := s.absoluteURL(req, "/media/abc.png"); got != "https://cdn.example.com/media/abc.png" {
		t.Errorf("自定义域名 = %q", got)
	}
}
