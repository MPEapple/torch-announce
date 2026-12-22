package main

import (
	"encoding/json"
	"io"
	"net/http"
)

// handlePreview 让管理页用同一套渲染器预览，避免"编辑器里一个样、客户端里另一个样"。
func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Body   string `json:"body"`
		Format string `json:"format"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes)).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	body, err := renderBody(Announcement{Body: in.Body, Format: in.Format})
	if err != nil {
		writeError(w, http.StatusBadRequest, "渲染失败")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(body))
}

// handlePostPage 给 WebView 直接用的整页 HTML，客户端不必自己渲染 Markdown。
func (s *Server) handlePostPage(w http.ResponseWriter, r *http.Request) {
	a, err := s.store.Get(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	page, err := renderPostPage(a)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "渲染失败")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=60")
	_, _ = w.Write([]byte(page))
}
