//go:build !unix

package main

// lockDataDir 在非 unix 平台上退化成空实现：那边没有 flock，
// 而且部署形态本来就是 Linux 容器，不值得为它引一个平台依赖。
func lockDataDir(dir string) (func(), error) {
	return func() {}, nil
}
