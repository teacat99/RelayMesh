package bridgeinst

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func sumsPath(version string) string {
	return "/cursor/sdk-bridge/releases/download/v" + version + "/" + checksumsAsset
}

func TestResolveHashBuiltinAndAPIAgree(t *testing.T) {
	plat := hostPlatKey(t)
	arch := []byte("archive-A")
	g := newFakeGH(t, "9.9.9", arch)
	withBuiltin(t, "9.9.9", plat, sha256Hex(arch), int64(len(arch)))
	c, _ := g.config(t, t.TempDir())
	c = c.withDefaults()
	rel, err := c.latestRelease(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	h, err := c.resolveHash(ctxT(t), "9.9.9", plat, rel)
	if err != nil {
		t.Fatal(err)
	}
	if h.SHA256 != sha256Hex(arch) || h.Size != int64(len(arch)) || strings.Join(h.Sources, ",") != "api,builtin" {
		t.Errorf("裁决结果不对：%+v", h)
	}
	if n := g.hits(sumsPath("9.9.9")); n != 0 {
		t.Errorf("已经有两条一致的依据，不该再去取校验文件（取了 %d 次）", n)
	}
}

func TestResolveHashConflicts(t *testing.T) {
	plat := hostPlatKey(t)
	arch := []byte("archive-A")
	other := strings.Repeat("ab", 32)

	t.Run("内置清单与接口 digest 不一致", func(t *testing.T) {
		g := newFakeGH(t, "9.9.9", arch)
		g.DigestSHA = other
		withBuiltin(t, "9.9.9", plat, sha256Hex(arch), int64(len(arch)))
		c, _ := g.config(t, t.TempDir())
		c = c.withDefaults()
		rel, _ := c.latestRelease(ctxT(t))
		_, err := c.resolveHash(ctxT(t), "9.9.9", plat, rel)
		if CodeOf(err) != CodeHashConflict || !strings.Contains(err.Error(), "builtin") || !strings.Contains(err.Error(), "api") {
			t.Fatalf("应当 hash_conflict 并点名双方：%v", err)
		}
	})
	t.Run("内置清单与校验文件不一致", func(t *testing.T) {
		g := newFakeGH(t, "9.9.9", arch)
		g.SumsMode = other
		withBuiltin(t, "9.9.9", plat, sha256Hex(arch), int64(len(arch)))
		c, _ := g.config(t, t.TempDir())
		_, err := c.withDefaults().resolveHash(ctxT(t), "9.9.9", plat, nil)
		if CodeOf(err) != CodeHashConflict || !strings.Contains(err.Error(), "sums") {
			t.Fatalf("应当 hash_conflict：%v", err)
		}
	})
	t.Run("手工钉的值与接口不一致", func(t *testing.T) {
		g := newFakeGH(t, "9.9.9", arch)
		c, _ := g.config(t, t.TempDir())
		c.ArchiveSHA256 = other
		c = c.withDefaults()
		rel, _ := c.latestRelease(ctxT(t))
		if _, err := c.resolveHash(ctxT(t), "9.9.9", plat, rel); CodeOf(err) != CodeHashConflict {
			t.Fatalf("应当 hash_conflict：%v", err)
		}
	})
	t.Run("内置清单与接口对大小的说法不一致", func(t *testing.T) {
		g := newFakeGH(t, "9.9.9", arch)
		withBuiltin(t, "9.9.9", plat, sha256Hex(arch), int64(len(arch))+1)
		c, _ := g.config(t, t.TempDir())
		c = c.withDefaults()
		rel, _ := c.latestRelease(ctxT(t))
		if _, err := c.resolveHash(ctxT(t), "9.9.9", plat, rel); CodeOf(err) != CodeHashConflict {
			t.Fatalf("应当 hash_conflict：%v", err)
		}
	})
}

func TestResolveHashSingleEvidencePlusSums(t *testing.T) {
	plat := hostPlatKey(t)
	arch := []byte("archive-B")
	sha := sha256Hex(arch)

	t.Run("内置 + 校验文件", func(t *testing.T) {
		g := newFakeGH(t, "9.9.9", arch)
		withBuiltin(t, "9.9.9", plat, sha, int64(len(arch)))
		c, _ := g.config(t, t.TempDir())
		h, err := c.withDefaults().resolveHash(ctxT(t), "9.9.9", plat, nil)
		if err != nil || strings.Join(h.Sources, ",") != "builtin,sums" {
			t.Fatalf("%+v %v", h, err)
		}
	})
	t.Run("内置 + 校验文件取不到：只靠内置也行", func(t *testing.T) {
		g := newFakeGH(t, "9.9.9", arch)
		g.SumsMode = "404"
		withBuiltin(t, "9.9.9", plat, sha, int64(len(arch)))
		c, _ := g.config(t, t.TempDir())
		h, err := c.withDefaults().resolveHash(ctxT(t), "9.9.9", plat, nil)
		if err != nil || strings.Join(h.Sources, ",") != "builtin" {
			t.Fatalf("%+v %v", h, err)
		}
	})
	t.Run("只有接口 digest + 校验文件", func(t *testing.T) {
		g := newFakeGH(t, "9.9.9", arch)
		c, _ := g.config(t, t.TempDir())
		c = c.withDefaults()
		rel, _ := c.latestRelease(ctxT(t))
		h, err := c.resolveHash(ctxT(t), "9.9.9", plat, rel)
		if err != nil || strings.Join(h.Sources, ",") != "api,sums" || h.SHA256 != sha {
			t.Fatalf("%+v %v", h, err)
		}
	})
	t.Run("只有手工钉 + 校验文件", func(t *testing.T) {
		g := newFakeGH(t, "9.9.9", arch)
		c, _ := g.config(t, t.TempDir())
		c.ArchiveSHA256 = "sha256:" + strings.ToUpper(sha) // 带前缀、大写也认
		h, err := c.withDefaults().resolveHash(ctxT(t), "9.9.9", plat, nil)
		if err != nil || strings.Join(h.Sources, ",") != "pin,sums" {
			t.Fatalf("%+v %v", h, err)
		}
	})
	t.Run("只有手工钉（校验文件取不到）", func(t *testing.T) {
		g := newFakeGH(t, "9.9.9", arch)
		g.SumsMode = "404"
		c, _ := g.config(t, t.TempDir())
		c.ArchiveSHA256 = sha
		h, err := c.withDefaults().resolveHash(ctxT(t), "9.9.9", plat, nil)
		if err != nil || strings.Join(h.Sources, ",") != "pin" {
			t.Fatalf("%+v %v", h, err)
		}
	})
}

func TestResolveHashNoTrustedSource(t *testing.T) {
	plat := hostPlatKey(t)
	g := newFakeGH(t, "9.9.9", []byte("archive-C"))
	g.APIDigest = false
	g.SumsMode = "404"
	c, _ := g.config(t, t.TempDir())
	c = c.withDefaults()
	rel, _ := c.latestRelease(ctxT(t))
	_, err := c.resolveHash(ctxT(t), "9.9.9", plat, rel)
	if CodeOf(err) != CodeNoTrustedHash {
		t.Fatalf("应当 no_trusted_hash：%v", err)
	}
	for _, want := range []string{"--archive-sha256", "内置清单"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误信息应当告诉用户怎么办（含 %q）：%s", want, err.Error())
		}
	}
	// 接口没给 digest 但接口 rel 不为空：与没有接口信息一样处理。
	if _, err := c.resolveHash(ctxT(t), "9.9.9", plat, nil); CodeOf(err) != CodeNoTrustedHash {
		t.Errorf("rel 为空也应当 no_trusted_hash：%v", err)
	}
}

func TestResolveHashInvalidPin(t *testing.T) {
	plat := hostPlatKey(t)
	g := newFakeGH(t, "9.9.9", []byte("x"))
	for _, pin := range []string{"zzz", strings.Repeat("a", 63), strings.Repeat("g", 64), "sha1:" + strings.Repeat("a", 40)} {
		c, _ := g.config(t, t.TempDir())
		c.ArchiveSHA256 = pin
		if _, err := c.withDefaults().resolveHash(ctxT(t), "9.9.9", plat, nil); CodeOf(err) != CodeInvalidArgument {
			t.Errorf("pin %q 应当 invalid_argument，得到 %v", pin, err)
		}
	}
}

func TestResolveHashIgnoresRedirectOnlyRelease(t *testing.T) {
	// 退路（只取到标签）没有 digest：不能当成「接口依据」。
	plat := hostPlatKey(t)
	g := newFakeGH(t, "9.9.9", []byte("archive-D"))
	g.SumsMode = "404"
	c, _ := g.config(t, t.TempDir())
	c = c.withDefaults()
	rel := &Release{Tag: "v9.9.9", Version: "9.9.9", Assets: map[string]Asset{AssetName(plat): {Name: AssetName(plat), Digest: "sha256:" + strings.Repeat("ab", 32)}}, Via: "redirect"}
	if _, err := c.resolveHash(ctxT(t), "9.9.9", plat, rel); CodeOf(err) != CodeNoTrustedHash {
		t.Errorf("redirect 来源的 rel 不该提供依据：%v", err)
	}
	// 版本不一致的接口结果也不能用。
	rel = &Release{Tag: "v9.9.8", Version: "9.9.8", Assets: rel.Assets, Via: "api"}
	if _, err := c.resolveHash(ctxT(t), "9.9.9", plat, rel); CodeOf(err) != CodeNoTrustedHash {
		t.Errorf("版本不一致的 rel 不该提供依据：%v", err)
	}
}

func TestFetchSumsHashParsing(t *testing.T) {
	plat := hostPlatKey(t)
	asset := AssetName(plat)
	want := strings.Repeat("ab", 32)
	for name, body := range map[string]string{
		"两个空格":     want + "  " + asset + "\n",
		"二进制标记 *":  want + " *" + asset + "\n",
		"CRLF":     "# comment\r\n" + want + "  " + asset + "\r\n",
		"大写十六进制":   strings.ToUpper(want) + "  " + asset + "\n",
		"前面还有别的附件": strings.Repeat("cd", 32) + "  other.tar.gz\n" + want + "  " + asset + "\n",
	} {
		body := body
		c := oddServer(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
		got, err := c.fetchSumsHash(ctxT(t), "9.9.9", asset, 2*time.Second)
		if err != nil || got != want {
			t.Errorf("%s：%q %v", name, got, err)
		}
	}
	for name, body := range map[string]string{
		"没有这个附件":    strings.Repeat("cd", 32) + "  other.tar.gz\n",
		"附件名只是前缀相同": want + "  " + asset + ".sig\n",
		"哈希太短":      "abcd  " + asset + "\n",
		"空":         "",
	} {
		body := body
		c := oddServer(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
		if _, err := c.fetchSumsHash(ctxT(t), "9.9.9", asset, 2*time.Second); CodeOf(err) != CodeNoTrustedHash {
			t.Errorf("%s：应当 no_trusted_hash，得到 %v", name, err)
		}
	}
	notFound := oddServer(t, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	if _, err := notFound.fetchSumsHash(ctxT(t), "9.9.9", asset, 2*time.Second); CodeOf(err) != CodeNoNetwork {
		t.Errorf("404 应当 no_network：%v", err)
	}
}

func TestDecideHash(t *testing.T) {
	a, b := strings.Repeat("aa", 32), strings.Repeat("bb", 32)
	if _, err := decideHash(nil, 0, "1.0.0", "x"); CodeOf(err) != CodeNoTrustedHash {
		t.Errorf("没有依据：%v", err)
	}
	h, err := decideHash([]evidence{{"pin", a}, {"api", a}, {"builtin", a}}, 7, "1.0.0", "x")
	if err != nil || h.SHA256 != a || h.Size != 7 || strings.Join(h.Sources, ",") != "api,builtin,pin" {
		t.Errorf("三条一致：%+v %v", h, err)
	}
	if _, err := decideHash([]evidence{{"api", a}, {"sums", b}}, 0, "1.0.0", "x"); CodeOf(err) != CodeHashConflict {
		t.Errorf("两条不一致：%v", err)
	}
	// 三条里只有一条不同也要拒绝（不是「少数服从多数」）。
	if _, err := decideHash([]evidence{{"api", a}, {"builtin", a}, {"sums", b}}, 0, "1.0.0", "x"); CodeOf(err) != CodeHashConflict {
		t.Errorf("三条里一条不同：%v", err)
	}
}

func TestNormalizeSHA256(t *testing.T) {
	good := strings.Repeat("0123456789abcdef", 4)
	for in, ok := range map[string]bool{
		good: true, strings.ToUpper(good): true, "sha256:" + good: true, "  " + good + "\n": true, "SHA256:" + strings.ToUpper(good): true,
		good[:63]: false, good + "0": false, "": false, strings.Repeat("g", 64): false, "md5:" + good: false,
	} {
		if _, got := normalizeSHA256(in); got != ok {
			t.Errorf("normalizeSHA256(%q) = %v；想要 %v", in, got, ok)
		}
	}
}
