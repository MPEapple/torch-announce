package main

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
)

// md 只开 GFM 里常用的部分。刻意不开 html.WithUnsafe：公告里的裸 HTML
// 会被转义，管理端填错也注入不进客户端 WebView。
var md = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithRendererOptions(html.WithHardWraps()),
)

// renderBody 把正文转成 HTML 片段。纯文本走转义 + 保留换行，不塞进 Markdown 解析器，
// 免得好端端的一条公告因为一个下划线变成斜体。
func renderBody(a Announcement) (template.HTML, error) {
	if a.Format != FormatMarkdown {
		escaped := template.HTMLEscapeString(a.Body)
		escaped = strings.ReplaceAll(escaped, "\r\n", "\n")
		return template.HTML(strings.ReplaceAll(escaped, "\n", "<br>\n")), nil
	}
	var buf bytes.Buffer
	if err := md.Convert([]byte(a.Body), &buf); err != nil {
		return "", err
	}
	return template.HTML(buf.String()), nil
}

var postPage = template.Must(template.New("post").Parse(`<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<title>{{.Title}}</title>
<style>
  :root { color-scheme: light dark; }
  body {
    margin: 0; padding: 16px 18px 28px;
    font: 15px/1.7 -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif;
    color: #1f2328; background: #fff; word-wrap: break-word;
  }
  @media (prefers-color-scheme: dark) {
    body { color: #e6e8eb; background: #16181c; }
    a { color: #6cb0f5; }
    pre, code { background: #22252b !important; }
    blockquote { border-color: #3a3f47; color: #a8adb5; }
    .media img { background: #22252b; }
    .files { display: grid; gap: 8px; margin: 6px 0 14px; }
  a.file {
    display: flex; align-items: center; gap: 10px; padding: 10px 13px;
    border: 1px solid #e5e7eb; border-radius: 10px; background: #fafbfc;
    color: #1f2328; font-size: 14px;
  }
  a.file .fname { flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  a.file .fsize { color: #6b7280; font-size: 12px; }
  a.file .fdl { color: #0b6bcb; font-size: 12px; }
  .doc { border-color: #2c3037; background: #1c1f24; }
    table th, table td { border-color: #2c3037; }
    hr { border-color: #2c3037; }
  }
  h1 { font-size: 20px; line-height: 1.35; margin: 0 0 14px; }
  .level { font-size: 12px; padding: 1px 8px; border-radius: 999px; margin-bottom: 12px; display: inline-block; }
  .level-warning { color: #b45309; background: #fff7ed; }
  .level-critical { color: #b91c1c; background: #fef2f2; }
  .level-info { display: none; }
  p { margin: 0 0 12px; }
  h2 { font-size: 17px; margin: 20px 0 10px; }
  h3 { font-size: 15px; margin: 16px 0 8px; }
  a { color: #0b6bcb; text-decoration: none; }
  ul, ol { padding-left: 22px; margin: 0 0 12px; }
  li { margin: 3px 0; }
  img { max-width: 100%; height: auto; border-radius: 8px; }
  code { background: #f2f4f7; padding: 1px 5px; border-radius: 4px; font-size: 13px; }
  pre { background: #f2f4f7; padding: 10px 12px; border-radius: 8px; overflow-x: auto; }
  pre code { background: none; padding: 0; }
  blockquote {
    margin: 0 0 12px; padding: 2px 0 2px 12px;
    border-left: 3px solid #d8dce2; color: #57606a;
  }
  table { border-collapse: collapse; width: 100%; margin: 0 0 12px; font-size: 14px; }
  th, td { border: 1px solid #e5e7eb; padding: 6px 9px; text-align: left; }
  hr { border: none; border-top: 1px solid #e5e7eb; margin: 18px 0; }
  .media { display: grid; gap: 8px; margin: 4px 0 14px; }
  .media img { display: block; width: 100%; background: #f2f4f7; }
  .files { display: grid; gap: 8px; margin: 6px 0 14px; }
  a.file {
    display: flex; align-items: center; gap: 10px; padding: 10px 13px;
    border: 1px solid #e5e7eb; border-radius: 10px; background: #fafbfc;
    color: #1f2328; font-size: 14px;
  }
  a.file .fname { flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  a.file .fsize { color: #6b7280; font-size: 12px; }
  a.file .fdl { color: #0b6bcb; font-size: 12px; }
  .doc {
    display: block; margin-top: 4px; padding: 11px 14px; border-radius: 10px;
    border: 1px solid #e5e7eb; background: #fafbfc; font-size: 14px;
  }
  .doc span { color: #6b7280; font-size: 12px; display: block; margin-top: 2px; }
</style>
</head>
<body>
{{if ne .Level "info"}}<div class="level level-{{.Level}}">{{.LevelLabel}}</div>{{end}}
<h1>{{.Title}}</h1>
<div class="body">{{.HTML}}</div>
{{if .Media}}
<div class="media">
{{range .Media}}<img src="{{.URL}}" alt="{{.Alt}}" loading="lazy">{{end}}
</div>
{{end}}
{{if .Attachments}}
<div class="files">
{{range .Attachments}}<a class="file" href="{{.URL}}" download rel="noopener"><span class="fname">{{.Name}}</span><span class="fsize">{{.Size}}</span><span class="fdl">下载</span></a>
{{end}}
</div>
{{end}}
{{if .DocURL}}<a class="doc" href="{{.DocURL}}">{{.DocTitle}}{{if not .DocTitle}}查看文档{{end}}<span>在浏览器中打开</span></a>{{end}}
</body>
</html>
`))

type postView struct {
	Title       string
	Level       string
	LevelLabel  string
	HTML        template.HTML
	Media       []Media
	Attachments []fileView
	DocURL      string
	DocTitle    string
}

type fileView struct {
	Name string
	URL  string
	Size string
}

func fileViews(in []Attachment) []fileView {
	out := make([]fileView, 0, len(in))
	for _, f := range in {
		out = append(out, fileView{Name: f.Name, URL: f.URL, Size: humanSize(f.Size)})
	}
	return out
}

// humanSize 只求一眼能看懂，不追求精确。
func humanSize(n int64) string {
	if n <= 0 {
		return ""
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB"}
	value := float64(n)
	for _, u := range units {
		value /= unit
		if value < unit {
			return fmt.Sprintf("%.1f %s", value, u)
		}
	}
	return fmt.Sprintf("%.1f TB", value/unit)
}

func renderPostPage(a Announcement) (string, error) {
	body, err := renderBody(a)
	if err != nil {
		return "", err
	}
	label := map[string]string{"warning": "重要", "critical": "紧急"}[a.Level]
	var buf bytes.Buffer
	err = postPage.Execute(&buf, postView{
		Title:       a.Title,
		Level:       a.Level,
		LevelLabel:  label,
		HTML:        body,
		Media:       a.Media,
		Attachments: fileViews(a.Attachments),
		DocURL:      a.DocURL,
		DocTitle:    a.DocTitle,
	})
	return buf.String(), err
}
