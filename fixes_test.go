package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// build 元数据（+ 之后）不参与版本比较。之前把 +xxx 误当成预发布标签，
// 1.4.0+build 会被判成小于 1.4.0，带构建号上报的客户端直接漏收公告。
func TestBuildMetadataIgnored(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.4.0+build", "1.4.0", 0},
		{"1.4.0+20260101.abc", "1.4.0", 0},
		{"1.4.1+g1a2b3c", "1.4.0", 1},
		{"1.4.0-rc1+build", "1.4.0", -1},
		{"v1.4.0+meta", "1.4.0-rc1", 1},
	}
	for _, c := range cases {
		if got := CompareVersion(c.a, c.b); got != c.want {
			t.Errorf("CompareVersion(%q, %q) = %d，期望 %d", c.a, c.b, got, c.want)
		}
	}
}

// 草稿只有带管理令牌才读得到，匿名拿到 ID 也不行。
func TestDraftDetailNotPublic(t *testing.T) {
	s, h := newTestServer(t)
	w := call(t, h, "POST", "/admin/api/announcements",
		`{"title":"内部草稿","body":"未发布内容","level":"info","published":false}`, "test-token")
	if w.Code != http.StatusCreated {
		t.Fatalf("创建 = %d %s", w.Code, w.Body)
	}
	var a Announcement
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}

	if got := call(t, h, "GET", "/v1/posts/"+a.ID, "", "").Code; got != http.StatusNotFound {
		t.Fatalf("匿名读草稿 = %d，期望 404", got)
	}
	page := call(t, h, "GET", "/v1/posts/"+a.ID, "", "test-token")
	if page.Code != http.StatusOK {
		t.Fatalf("管理员预览草稿 = %d，期望 200", page.Code)
	}
	if !strings.Contains(page.Body.String(), "未发布内容") {
		t.Fatal("预览页没渲染正文")
	}
	if cc := page.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("草稿预览 Cache-Control = %q，期望 no-store", cc)
	}
	if items := s.decodeFeed(t, call(t, h, "GET", "/v1/feed", "", "").Body.Bytes()); len(items) != 0 {
		t.Fatalf("草稿出现在 feed 里: %+v", items)
	}
}

// 单独的 \r（老式 Mac 换行）也要变成换行，不能留在 HTML 里。
func TestPlainBodyLoneCarriageReturn(t *testing.T) {
	got, err := renderBody(Announcement{Body: "第一行\r第二行\r\n第三行", Format: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsRune(string(got), '\r') {
		t.Fatalf("渲染结果还带 \\r: %q", string(got))
	}
	if n := strings.Count(string(got), "<br>"); n != 2 {
		t.Fatalf("换行数 = %d，期望 2: %q", n, string(got))
	}
}

// feed 不能给长 max-age，critical 公告要能立刻生效；ETag 仍要支持 304。
func TestFeedCacheAllowsRevalidation(t *testing.T) {
	_, h := newTestServer(t)
	w := call(t, h, "GET", "/v1/feed", "", "")
	if cc := w.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("Cache-Control = %q，期望 no-cache", cc)
	}
	etag := w.Header().Get("ETag")
	if etag == "" {
		t.Fatal("缺少 ETag")
	}
	r := httptest.NewRequest("GET", "/v1/feed", nil)
	r.Header.Set("If-None-Match", etag)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("带 ETag 复查 = %d，期望 304", rec.Code)
	}
}

// RFC 5987 的 filename* 只允许 attr-char，' ( ) * 必须转义。
func TestDispositionEscapesAttrChar(t *testing.T) {
	cd := disposition("a'b(c)*d.zip")
	_, star, ok := strings.Cut(cd, "filename*=UTF-8''")
	if !ok {
		t.Fatalf("缺少 filename*: %q", cd)
	}
	if strings.ContainsAny(star, "'()*") {
		t.Fatalf("filename* 里留了非法字符: %q", star)
	}
	if star != "a%27b%28c%29%2Ad.zip" {
		t.Fatalf("转义结果 = %q", star)
	}
	if !strings.HasPrefix(cd, `attachment; filename="a'b(c)*d.zip";`) {
		t.Fatalf("ASCII 兜底名不该被动手脚: %q", cd)
	}
}

// 管理页是操作界面，必须每次回源，不能被缓存成旧版本。
func TestAdminPageNotCached(t *testing.T) {
	_, h := newTestServer(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/admin/", nil))
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q，期望 no-store", cc)
	}
}

// 表单里没有文件字段时要给明确的 400，而不是 413 让人以为文件太大。
func TestFileUploadMissingPart(t *testing.T) {
	_, h := newTestServer(t)
	req := httptest.NewRequest("POST", "/admin/api/files", strings.NewReader("x=1"))
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非 multipart = %d，期望 400: %s", rec.Code, rec.Body.String())
	}
}

// 大小写不同的 bearer 方案名应当照常通过（RFC 7235 方案名不区分大小写）。
func TestBearerSchemeCaseInsensitive(t *testing.T) {
	_, h := newTestServer(t)
	req := httptest.NewRequest("GET", "/admin/api/announcements", nil)
	req.Header.Set("Authorization", "bearer test-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("小写 bearer = %d，期望 200", rec.Code)
	}
}
