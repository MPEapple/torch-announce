//go:build unix

package main

import "testing"

// 第二个实例必须起不来：两个进程各写一份 announcements.json 会互相覆盖。
func TestLockDataDirExclusive(t *testing.T) {
	dir := t.TempDir()
	unlock, err := lockDataDir(dir)
	if err != nil {
		t.Fatalf("第一次加锁失败: %v", err)
	}
	if _, err := lockDataDir(dir); err == nil {
		t.Fatal("同一目录竟然能加两次锁")
	}
	unlock()
	unlock2, err := lockDataDir(dir)
	if err != nil {
		t.Fatalf("释放后应能重新加锁: %v", err)
	}
	unlock2()
}
