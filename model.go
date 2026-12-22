package main

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Level 决定客户端怎么展示：普通列表、高亮、还是覆盖式弹窗。
// 单条公告能挂多少：公告是通知，不是相册，也不是网盘。
const (
	maxMedia       = 9
	maxAttachments = 12
)

const (
	LevelInfo     = "info"
	LevelWarning  = "warning"
	LevelCritical = "critical"
)

// Target 描述一条公告该发给谁。字段为空表示不限制。
//
// 版本号用语义版本比较，闭区间；Mc 与 Channel 是精确匹配的枚举。
// 这样同一条公告不必给每个版本各写一遍。
type Target struct {
	LauncherMin string   `json:"launcher_min,omitempty"`
	LauncherMax string   `json:"launcher_max,omitempty"`
	LauncherEq  string   `json:"launcher_eq,omitempty"`
	Mc          []string `json:"mc,omitempty"`
	Channel     []string `json:"channel,omitempty"`
}

// 正文格式。plain 原样显示，markdown 由客户端或服务端渲染成富文本。
const (
	FormatPlain    = "plain"
	FormatMarkdown = "markdown"
)

// Media 是公告里直接显示的图片 / GIF。单独列出来是为了让不支持 Markdown 的
// 老客户端也能展示，不必解析正文。
type Media struct {
	URL  string `json:"url"`
	Alt  string `json:"alt,omitempty"`
	Kind string `json:"kind,omitempty"` // png | jpg | gif | webp
}

// Attachment 是挂在公告上的文件，任意格式。客户端一般渲染成「下载 xxx」一行，
// 正文里也可以用 Markdown 链接指向同一个 URL，两种方式等价。
type Attachment struct {
	Name   string `json:"name"`             // 原始文件名，下载时原样还原
	URL    string `json:"url"`              // /files/<hash>/<name>
	Size   int64  `json:"size,omitempty"`   // 字节
	SHA256 string `json:"sha256,omitempty"` // 供客户端校验完整性
	Mime   string `json:"mime,omitempty"`
}

// Announcement 是服务端存储的完整记录，管理端看到的就是它。
type Announcement struct {
	ID          string       `json:"id"`
	Title       string       `json:"title"`
	Body        string       `json:"body"`
	Format      string       `json:"format,omitempty"`
	Level       string       `json:"level"`
	Pinned      bool         `json:"pinned"`
	Dismissible bool         `json:"dismissible"`
	Published   bool         `json:"published"`
	Media       []Media      `json:"media,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	DocURL      string       `json:"doc_url,omitempty"`
	DocTitle    string       `json:"doc_title,omitempty"`
	Targets     Target       `json:"targets"`
	ExpiresAt   *time.Time   `json:"expires_at,omitempty"`
	CreatedAt   time.Time    `json:"created_at"`
	UpdatedAt   time.Time    `json:"updated_at"`
}

// Item 是发给客户端的投影，刻意不带目标条件、创建时间这些内部字段。
type Item struct {
	ID          string       `json:"id"`
	Title       string       `json:"title"`
	Body        string       `json:"body"`
	Format      string       `json:"format,omitempty"`
	Level       string       `json:"level"`
	Pinned      bool         `json:"pinned"`
	Dismissible bool         `json:"dismissible"`
	Media       []Media      `json:"media,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	DocURL      string       `json:"doc_url,omitempty"`
	DocTitle    string       `json:"doc_title,omitempty"`
	UpdatedAt   time.Time    `json:"updated_at"`
}

// Payload 是参与签名的部分，必须与客户端验签时字节一致，
// 因此单独定义、字段固定、不塞任何随机值。
type Payload struct {
	V     int    `json:"v"`
	Items []Item `json:"items"`
}

// Feed 是响应外层。payload 以 base64 传递原始字节：客户端解码后直接验签，
// 不依赖 JSON 反序列化再序列化的结果，避免字段顺序或数字格式差异导致验签失败。
type Feed struct {
	Payload string `json:"payload"`
	Sig     string `json:"sig"`
}

func (a *Announcement) normalize() {
	a.Title = strings.TrimSpace(a.Title)
	a.Body = strings.TrimSpace(a.Body)
	if a.Level == "" {
		a.Level = LevelInfo
	}
	if a.Format == "" {
		a.Format = FormatPlain
	}
	a.DocURL = strings.TrimSpace(a.DocURL)
	a.DocTitle = strings.TrimSpace(a.DocTitle)
	for i := range a.Media {
		a.Media[i].URL = strings.TrimSpace(a.Media[i].URL)
		a.Media[i].Alt = strings.TrimSpace(a.Media[i].Alt)
		a.Media[i].Kind = strings.TrimSpace(a.Media[i].Kind)
	}
	for i := range a.Attachments {
		a.Attachments[i].Name = strings.TrimSpace(a.Attachments[i].Name)
		a.Attachments[i].URL = strings.TrimSpace(a.Attachments[i].URL)
		a.Attachments[i].Mime = strings.TrimSpace(a.Attachments[i].Mime)
	}
	a.Targets.normalize()
}

func (t *Target) normalize() {
	t.LauncherMin = strings.TrimSpace(t.LauncherMin)
	t.LauncherMax = strings.TrimSpace(t.LauncherMax)
	t.LauncherEq = strings.TrimSpace(t.LauncherEq)
	t.Mc = trimAll(t.Mc)
	t.Channel = trimAll(t.Channel)
}

func (a *Announcement) validate() error {
	if a.Title == "" {
		return errors.New("标题不能为空")
	}
	if a.Body == "" {
		return errors.New("正文不能为空")
	}
	switch a.Level {
	case LevelInfo, LevelWarning, LevelCritical:
	default:
		return fmt.Errorf("未知级别 %q，只能是 info / warning / critical", a.Level)
	}
	switch a.Format {
	case FormatPlain, FormatMarkdown:
	default:
		return fmt.Errorf("未知正文格式 %q，只能是 plain / markdown", a.Format)
	}
	if err := validateMedia(a.Media); err != nil {
		return err
	}
	if err := validateAttachments(a.Attachments); err != nil {
		return err
	}
	if a.DocURL != "" && !validLink(a.DocURL) {
		return fmt.Errorf("文档地址 %q 不合法", a.DocURL)
	}
	return a.Targets.validate()
}

func validateMedia(media []Media) error {
	if len(media) > maxMedia {
		return fmt.Errorf("图片最多 %d 张", maxMedia)
	}
	for i, m := range media {
		if !validLink(m.URL) {
			return fmt.Errorf("第 %d 个媒体地址 %q 不合法，需要 http(s) 链接或 /media/ 路径", i+1, m.URL)
		}
	}
	return nil
}

func validateAttachments(files []Attachment) error {
	if len(files) > maxAttachments {
		return fmt.Errorf("最多挂 %d 个附件", maxAttachments)
	}
	for i, f := range files {
		if f.Name == "" {
			return fmt.Errorf("第 %d 个附件缺少文件名", i+1)
		}
		if !validLink(f.URL) {
			return fmt.Errorf("第 %d 个附件地址 %q 不合法", i+1, f.URL)
		}
	}
	return nil
}

// validate 只查"条件本身说得通"，不查它能否命中任何客户端。
func (t *Target) validate() error {
	for _, v := range []string{t.LauncherMin, t.LauncherMax, t.LauncherEq} {
		if v != "" && parseVersion(v) == nil {
			return fmt.Errorf("版本号 %q 无法解析，请写成 1.4.2 这种形式", v)
		}
	}
	if t.LauncherEq != "" && (t.LauncherMin != "" || t.LauncherMax != "") {
		return errors.New("launcher_eq 与区间条件不能同时使用")
	}
	if t.LauncherMin != "" && t.LauncherMax != "" &&
		CompareVersion(t.LauncherMin, t.LauncherMax) > 0 {
		return errors.New("版本区间下限大于上限")
	}
	return nil
}

func trimAll(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isHTTPURL(s string) bool {
	return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")
}

// validLink 允许外链，也允许本站上传后的相对路径，管理页直接插入的就是后者。
func validLink(s string) bool {
	return isHTTPURL(s) || strings.HasPrefix(s, "/media/") || strings.HasPrefix(s, "/files/")
}
