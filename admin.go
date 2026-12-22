package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
)

const maxBodyBytes = 1 << 20

func (s *Server) handleList(w http.ResponseWriter, _ *http.Request) {
	items := s.store.List()
	// 管理端按创建时间倒序看，最新改的排在最前。
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].UpdatedAt.After(items[j].UpdatedAt)
	})
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) {
	body, err := decodeAnnouncement(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	saved, err := s.store.Create(*body)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	body, err := decodeAnnouncement(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	saved, err := s.store.Update(r.PathValue("id"), func(a *Announcement) {
		// 整体覆盖，避免"想清空某个字段却因为省略而保留旧值"。
		a.Title = body.Title
		a.Body = body.Body
		a.Level = body.Level
		a.Pinned = body.Pinned
		a.Dismissible = body.Dismissible
		a.Published = body.Published
		a.Targets = body.Targets
		a.ExpiresAt = body.ExpiresAt
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Delete(r.PathValue("id")); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func decodeAnnouncement(r *http.Request) (*Announcement, error) {
	var a Announcement
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return nil, errors.New("请求体不是合法 JSON，或包含未知字段")
	}
	return &a, nil
}

func writeStoreError(w http.ResponseWriter, err error) {
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusNotFound, "公告不存在")
		return
	}
	writeError(w, http.StatusBadRequest, err.Error())
}
