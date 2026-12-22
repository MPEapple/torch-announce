//go:build unix

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// lockDataDir 独占 data 目录。
// 两个进程同时写同一个 announcements.json 不只是互相覆盖：各自还会把对方的
// 写入当成不存在，用自己内存里的旧状态整体写回去，一次操作就能让另一边的公告消失。
// 所以第二个实例直接起不来，比"看起来正常但数据在慢慢丢"好得多。
func lockDataDir(dir string) (func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s 已被另一个实例占用", dir)
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
