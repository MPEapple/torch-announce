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
	// 按更新时间倒序：刚改过的那条排最前，比按创建时间更贴近"我在改什么"。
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
		// 整体覆盖。逐字段赋值一旦漏掉一个，那个字段就会静默永远改不动
		// （Format / Media / Attachments 就这样漏过一次），ID 与 CreatedAt 由 store 兜底。
		*a = *body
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
