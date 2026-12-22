package main

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// Query 是客户端带上来的设备画像。缺项表示客户端不知道或没传。
type Query struct {
	Launcher string
	Mc       string
	Channel  string
}

// Filter 先挑出当前可见的公告，再按置顶 + 时间倒序排好。
func Filter(all []Announcement, q Query, now time.Time) []Announcement {
	out := make([]Announcement, 0, len(all))
	for _, a := range all {
		if a.matches(q, now) {
			out = append(out, a)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

func (a *Announcement) matches(q Query, now time.Time) bool {
	if !a.Published {
		return false
	}
	if a.ExpiresAt != nil && !a.ExpiresAt.After(now) {
		return false
	}
	if !a.Targets.matchLauncher(q.Launcher) {
		return false
	}
	if !matchEnum(a.Targets.Mc, q.Mc) {
		return false
	}
	return matchEnum(a.Targets.Channel, q.Channel)
}

// matchLauncher 对"限定版本"的公告采取保守策略：客户端没报版本就不推，
// 宁可漏发也不要让老版本收到只针对新版本的提示。
func (t *Target) matchLauncher(v string) bool {
	limited := t.LauncherEq != "" || t.LauncherMin != "" || t.LauncherMax != ""
	if !limited {
		return true
	}
	if v == "" {
		return false
	}
	if t.LauncherEq != "" {
		return CompareVersion(v, t.LauncherEq) == 0
	}
	if t.LauncherMin != "" && CompareVersion(v, t.LauncherMin) < 0 {
		return false
	}
	if t.LauncherMax != "" && CompareVersion(v, t.LauncherMax) > 0 {
		return false
	}
	return true
}

// matchEnum 对枚举条件同样保守：公告限定了取值而客户端没报，就不推。
func matchEnum(want []string, got string) bool {
	if len(want) == 0 {
		return true
	}
	if got == "" {
		return false
	}
	for _, w := range want {
		if strings.EqualFold(w, got) {
			return true
		}
	}
	return false
}

type version struct {
	nums []int
	pre  string
}

func parseVersion(raw string) *version {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if s == "" {
		return nil
	}
	v := &version{}
	// 语义版本里 + 之后是 build 元数据，不参与比较，必须先砍掉；
	// 只有 - 之后才是预发布标签。混在一起会把 1.4.0+build 判成低于 1.4.0，
	// 客户端只要上报带 build 的版本号，针对该版本的公告就永远发不出去。
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '-'); i >= 0 {
		v.pre = s[i+1:]
		s = s[:i]
	}
	for _, part := range strings.Split(s, ".") {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return nil
		}
		v.nums = append(v.nums, n)
	}
	if len(v.nums) == 0 {
		return nil
	}
	return v
}

// CompareVersion 返回 -1 / 0 / 1。解析不了的版本一律当作最小，不会误判成"满足条件"。
func CompareVersion(a, b string) int {
	va, vb := parseVersion(a), parseVersion(b)
	switch {
	case va == nil && vb == nil:
		return 0
	case va == nil:
		return -1
	case vb == nil:
		return 1
	}
	n := len(va.nums)
	if len(vb.nums) > n {
		n = len(vb.nums)
	}
	for i := 0; i < n; i++ {
		x, y := 0, 0
		if i < len(va.nums) {
			x = va.nums[i]
		}
		if i < len(vb.nums) {
			y = vb.nums[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	// 正式版高于同名预发布版：1.4.0 > 1.4.0-rc1
	switch {
	case va.pre == vb.pre:
		return 0
	case va.pre == "":
		return 1
	case vb.pre == "":
		return -1
	default:
		return comparePrerelease(va.pre, vb.pre)
	}
}

// comparePrerelease 逐段比较预发布标签：数字段按数值，字母段按字典序，
// 数字段整体低于字母段（语义版本就是这么定的）。
// 直接拿字符串比会把 rc10 判成小于 rc2 —— 这是发版顺序上会真出错的地方。
func comparePrerelease(a, b string) int {
	pa, pb := splitPrerelease(a), splitPrerelease(b)
	for i := 0; i < len(pa) || i < len(pb); i++ {
		if i >= len(pa) {
			return -1 // 段数少的更低：1.0.0-rc < 1.0.0-rc.1
		}
		if i >= len(pb) {
			return 1
		}
		na, aIsNum := strconv.Atoi(pa[i])
		nb, bIsNum := strconv.Atoi(pb[i])
		switch {
		case aIsNum == nil && bIsNum == nil:
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
		case aIsNum == nil:
			return -1
		case bIsNum == nil:
			return 1
		default:
			if c := strings.Compare(pa[i], pb[i]); c != 0 {
				return c
			}
		}
	}
	return 0
}

// splitPrerelease 在分隔符和"字母/数字交界"两处切段。
// 这样 rc2 与 rc.2 会被切成同一组 ["rc","2"]，不会因为写法不同比出两种结果。
func splitPrerelease(s string) []string {
	var out []string
	var cur []rune
	lastDigit := false
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = nil
		}
	}
	for _, r := range s {
		if r == '.' || r == '-' || r == '+' {
			flush()
			continue
		}
		isDigit := r >= '0' && r <= '9'
		if len(cur) > 0 && isDigit != lastDigit {
			flush()
		}
		cur = append(cur, r)
		lastDigit = isDigit
	}
	flush()
	return out
}

func toItem(a Announcement) Item {
	return Item{
		ID:          a.ID,
		Title:       a.Title,
		Body:        a.Body,
		Format:      a.Format,
		Level:       a.Level,
		Pinned:      a.Pinned,
		Dismissible: a.Dismissible,
		Media:       a.Media,
		Attachments: a.Attachments,
		DocURL:      a.DocURL,
		DocTitle:    a.DocTitle,
		UpdatedAt:   a.UpdatedAt,
	}
}
