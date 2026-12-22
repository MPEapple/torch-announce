package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 回归：编辑公告漏字段。曾经 Media / Attachments / Format / DocURL 在 PUT 时被静默丢弃，
// 用户在管理页传了图、改了格式，保存后什么都没变。
func TestUpdateKeepsEveryEditableField(t *testing.T) {
	_, h := newTestServer(t)

	create, _ := json.Marshal(Announcement{
		Title: "先说一句", Body: "旧正文", Format: FormatPlain, Level: LevelInfo,
		Published: true, Dismissible: true,
	})
	req := httptest.NewRequest("POST", "/admin/api/announcements", bytes.NewReader(create))
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("建公告 %d: %s", w.Code, w.Body.String())
	}
	var saved Announcement
	json.Unmarshal(w.Body.Bytes(), &saved)

	update, _ := json.Marshal(Announcement{
		Title:       "改完的标题",
		Body:        "# 新正文",
		Format:      FormatMarkdown,
		Level:       LevelWarning,
		Published:   true,
		Dismissible: false,
		Media:       []Media{{URL: "/media/0123456789abcdef.png", Alt: "图"}},
		Attachments: []Attachment{{Name: "包.zip", URL: "/files/0123456789abcdef/包.zip", Size: 1024}},
		DocURL:      "https://example.com/doc",
		DocTitle:    "完整说明",
	})
	req = httptest.NewRequest("PUT", "/admin/api/announcements/"+saved.ID, bytes.NewReader(update))
	req.Header.Set("Authorization", "Bearer test-token")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("改公告 %d: %s", w.Code, w.Body.String())
	}

	var got Announcement
	json.Unmarshal(w.Body.Bytes(), &got)
	if got.Format != FormatMarkdown {
		t.Errorf("format 没保存: %q", got.Format)
	}
	if len(got.Media) != 1 || got.Media[0].URL != "/media/0123456789abcdef.png" {
		t.Errorf("media 没保存: %+v", got.Media)
	}
	if len(got.Attachments) != 1 || got.Attachments[0].Name != "包.zip" {
		t.Errorf("attachments 没保存: %+v", got.Attachments)
	}
	if got.DocURL != "https://example.com/doc" || got.DocTitle != "完整说明" {
		t.Errorf("文档链接没保存: %q / %q", got.DocURL, got.DocTitle)
	}
	if got.Dismissible {
		t.Error("dismissible 改成 false 没生效")
	}
	if got.ID != saved.ID {
		t.Errorf("ID 被改了: %q → %q", saved.ID, got.ID)
	}
	if !got.CreatedAt.Equal(saved.CreatedAt) {
		t.Error("CreatedAt 被覆盖了")
	}
}

// 回归：图片哈希以前只算前 512 字节，两张头部相同的图会撞成同一个文件名，
// 第二张直接复用第一张的地址，用户看到的是串图。
func TestUploadDistinctImagesWithSameHead(t *testing.T) {
	_, h := newTestServer(t)

	head := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 504)...)
	if len(head) != 512 {
		t.Fatalf("头长度 %d", len(head))
	}
	imgA := append(append([]byte{}, head...), []byte("AAAA")...)
	imgB := append(append([]byte{}, head...), []byte("BBBB")...)

	a := uploadTo(t, h, "/admin/api/media", "a.png", imgA, "test-token")
	b := uploadTo(t, h, "/admin/api/media", "b.png", imgB, "test-token")
	if a.Code != http.StatusCreated || b.Code != http.StatusCreated {
		t.Fatalf("上传失败: %d / %d", a.Code, b.Code)
	}

	var da, db struct {
		URL string `json:"url"`
	}
	json.Unmarshal(a.Body.Bytes(), &da)
	json.Unmarshal(b.Body.Bytes(), &db)
	if da.URL == db.URL {
		t.Fatalf("两张不同的图拿到了同一个地址: %s", da.URL)
	}

	// 各自下回来必须还是自己。
	if got := call(t, h, "GET", da.URL, "", ""); !bytes.Equal(got.Body.Bytes(), imgA) {
		t.Error("第一张图内容不对")
	}
	if got := call(t, h, "GET", db.URL, "", ""); !bytes.Equal(got.Body.Bytes(), imgB) {
		t.Error("第二张图内容不对")
	}
}

// 回归：预发布标签不能按字符串比，否则 rc10 会排在 rc2 前面。
func TestComparePrereleaseOrder(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.4.0-rc2", "1.4.0-rc10", -1},
		{"1.4.0-rc10", "1.4.0-rc2", 1},
		{"1.4.0", "1.4.0-rc10", 1},
		{"1.4.0-beta", "1.4.0-rc1", -1},
		{"1.4.0-rc", "1.4.0-rc.1", -1},
		{"1.4.0", "1.4.0", 0},
		{"1.4", "1.4.0", 0},
	}
	for _, c := range cases {
		if got := CompareVersion(c.a, c.b); got != c.want {
			t.Errorf("CompareVersion(%q, %q) = %d, 期望 %d", c.a, c.b, got, c.want)
		}
	}
}

// 附件与媒体分居两个接口，别让它们的地址模式跑偏。
func TestAbsoluteURLModes(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Host = "announce.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")

	cases := []struct {
		base string
		want string
	}{
		{"auto", "https://announce.example.com/files/ab/file.zip"},
		{"", "/files/ab/file.zip"},
		{"https://cdn.example.com/", "https://cdn.example.com/files/ab/file.zip"},
	}
	for _, c := range cases {
		s := &Server{baseURL: c.base}
		if got := s.absoluteURL(req, "/files/ab/file.zip"); got != c.want {
			t.Errorf("baseURL=%q 得到 %q, 期望 %q", c.base, got, c.want)
		}
	}
}
