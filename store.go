package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Store 用单个 JSON 文件存公告。公告条数是几十级的，上一个数据库只会增加部署负担。
// 所有写入都先落盘再生效，磁盘写失败时内存保持原样。
type Store struct {
	mu    sync.RWMutex
	path  string
	items []Announcement
}

var errNotFound = errors.New("公告不存在")

// invalidError 表示用户输入不合法，调用方该改请求（400）。
// 与磁盘写失败、JSON 编码失败这类服务端故障区分开，后者必须报 500。
type invalidError struct{ msg string }

func (e invalidError) Error() string { return e.msg }

func NewStore(path string) (*Store, error) {
	s := &Store{path: path}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, err
	}
	if len(raw) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s.items); err != nil {
		return nil, fmt.Errorf("解析 %s 失败: %w", path, err)
	}
	return s, nil
}

// List 返回切片副本：增删元素、改元素字段都不会影响存储。
// 元素内部的 []Media / []Attachments 仍是共享底层数组，调用方只读。
func (s *Store) List() []Announcement {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Announcement(nil), s.items...)
}

func (s *Store) Get(id string) (Announcement, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, a := range s.items {
		if a.ID == id {
			return a, nil
		}
	}
	return Announcement{}, errNotFound
}

func (s *Store) Create(a Announcement) (Announcement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	a.ID = newID(now)
	a.CreatedAt, a.UpdatedAt = now, now
	return s.save(append(append([]Announcement(nil), s.items...), a), a)
}

func (s *Store) Update(id string, fn func(*Announcement)) (Announcement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := append([]Announcement(nil), s.items...)
	for i := range next {
		if next[i].ID != id {
			continue
		}
		fn(&next[i])
		next[i].ID = id
		next[i].CreatedAt = s.items[i].CreatedAt
		next[i].UpdatedAt = time.Now().UTC()
		return s.save(next, next[i])
	}
	return Announcement{}, errNotFound
}

func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := make([]Announcement, 0, len(s.items))
	found := false
	for _, a := range s.items {
		if a.ID == id {
			found = true
			continue
		}
		next = append(next, a)
	}
	if !found {
		return errNotFound
	}
	if err := writeFile(s.path, next); err != nil {
		return err
	}
	s.items = next
	return nil
}

// save 统一走"校验 → 落盘 → 提交换"，三个写操作都复用。
func (s *Store) save(next []Announcement, changed Announcement) (Announcement, error) {
	changed.normalize()
	if err := changed.validate(); err != nil {
		return Announcement{}, invalidError{err.Error()}
	}
	for i := range next {
		if next[i].ID == changed.ID {
			next[i] = changed
		}
	}
	if err := writeFile(s.path, next); err != nil {
		return Announcement{}, err
	}
	s.items = next
	return changed, nil
}

// writeFile 写临时文件再 rename，进程中途被杀不会留下半个 JSON。
func writeFile(path string, items []Announcement) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return err
	}
	// 固定叫 xxx.tmp 的话，两个进程同时写会往同一个文件里交错，
	// rename 出来的 JSON 可能半新半旧。CreateTemp 让每次写互相独立。
	f, err := os.CreateTemp(filepath.Dir(path), ".announcements-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err = f.Write(raw); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err = f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	// rename 本身是原子的，但目录项要等目录 fsync 才真正落盘。
	// 少了这一步，掉电后可能回到上一版 JSON —— 刚发出去的公告就白发了。
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// newID 用时间戳保证可排序，后缀随机避免同毫秒撞号。
func newID(t time.Time) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return t.Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
}
