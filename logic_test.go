package main

import (
	"testing"
	"time"
)

func TestCompareVersion(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.4.2", "1.4.2", 0},
		{"1.4.2", "1.4.10", -1},
		{"1.5", "1.4.9", 1},
		{"v1.4.2", "1.4.2", 0},
		{"1.4", "1.4.0", 0},
		{"1.4.0-beta", "1.4.0", -1},
		{"1.4.0-rc1", "1.4.0-beta", 1},
		{"2.0", "10.0", -1},
		{"", "1.0", -1},
		{"abc", "1.0", -1},
		{"1.0", "abc", 1},
	}
	for _, c := range cases {
		if got := CompareVersion(c.a, c.b); got != c.want {
			t.Errorf("CompareVersion(%q,%q)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestMatchLauncherRange(t *testing.T) {
	target := Target{LauncherMin: "1.4.0", LauncherMax: "1.6.0"}
	cases := map[string]bool{
		"1.3.9": false,
		"1.4.0": true,
		"1.5.2": true,
		"1.6.0": true,
		"1.6.1": false,
		"":      false, // 客户端没报版本，限定版本的公告不推
	}
	for v, want := range cases {
		if got := target.matchLauncher(v); got != want {
			t.Errorf("launcher %q => %v want %v", v, got, want)
		}
	}
}

func TestFilterVisibility(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour)
	future := now.Add(time.Hour)

	all := []Announcement{
		{ID: "live", Title: "上线", Body: "正文", Level: LevelInfo, Published: true, CreatedAt: now.Add(-2 * time.Hour)},
		{ID: "draft", Title: "草稿", Body: "正文", Level: LevelInfo, Published: false},
		{ID: "expired", Title: "过期", Body: "正文", Level: LevelInfo, Published: true, ExpiresAt: &past},
		{ID: "future", Title: "未到期", Body: "正文", Level: LevelInfo, Published: true, ExpiresAt: &future},
		{ID: "pinned", Title: "置顶", Body: "正文", Level: LevelWarning, Published: true, Pinned: true, CreatedAt: now.Add(-5 * time.Hour)},
	}

	got := Filter(all, Query{}, now)
	ids := make([]string, 0, len(got))
	for _, a := range got {
		ids = append(ids, a.ID)
	}
	want := []string{"pinned", "live", "future"}
	if len(ids) != len(want) {
		t.Fatalf("可见公告 = %v，期望 %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("顺序 = %v，期望 %v", ids, want)
		}
	}
}

func TestFilterByMcAndChannel(t *testing.T) {
	now := time.Now()
	all := []Announcement{{
		ID: "mc-only", Title: "1.20 兼容性", Body: "正文", Level: LevelInfo, Published: true,
		Targets: Target{Mc: []string{"1.20.1"}, Channel: []string{"stable"}},
	}}

	cases := []struct {
		q    Query
		want bool
	}{
		{Query{Mc: "1.20.1", Channel: "stable"}, true},
		{Query{Mc: "1.20.1", Channel: "beta"}, false},
		{Query{Mc: "1.21", Channel: "stable"}, false},
		{Query{Channel: "stable"}, false}, // 限定 MC 但没报 MC
		{Query{}, false},
	}
	for _, c := range cases {
		got := len(Filter(all, c.q, now)) == 1
		if got != c.want {
			t.Errorf("%+v => %v want %v", c.q, got, c.want)
		}
	}
}

func TestValidate(t *testing.T) {
	bad := []Announcement{
		{Title: "", Body: "x", Level: LevelInfo},
		{Title: "t", Body: "", Level: LevelInfo},
		{Title: "t", Body: "b", Level: "urgent"},
		{Title: "t", Body: "b", Level: LevelInfo, Targets: Target{LauncherMin: "1.x"}},
		{Title: "t", Body: "b", Level: LevelInfo, Targets: Target{LauncherEq: "1.0", LauncherMin: "1.0"}},
		{Title: "t", Body: "b", Level: LevelInfo, Targets: Target{LauncherMin: "2.0", LauncherMax: "1.0"}},
	}
	for i, a := range bad {
		a.normalize()
		if err := a.validate(); err == nil {
			t.Errorf("第 %d 条应当校验失败: %+v", i, a)
		}
	}
	ok := Announcement{Title: "t", Body: "b", Targets: Target{LauncherMin: "1.0", LauncherMax: "2.0"}}
	ok.normalize()
	if err := ok.validate(); err != nil {
		t.Errorf("合法公告被拒: %v", err)
	}
}
