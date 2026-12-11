package bridgeinst

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Asset 是官方发布里的一个附件。Digest 是官方 API 给的 "sha256:<hex>"（可能为空）。
type Asset struct {
	Name   string
	Size   int64
	Digest string
	URL    string
}

// Release 是官方的一个发布。Via 说明信息怎么来的：api（直连 api.github.com，有附件 digest）或 redirect（只取到了标签，没有 digest）。
type Release struct {
	Tag     string
	Version string
	Assets  map[string]Asset
	Via     string
}

type apiRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name               string `json:"name"`
		Size               int64  `json:"size"`
		Digest             string `json:"digest"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

// latestRelease 取官方最新正式发布：先 api.github.com；够不着（限额 / 不通）时退到 github.com 的 /releases/latest 重定向取标签（没有 digest）。
// API 的失败原因（限额之类）在退路也失败时一并说明。
func (c Config) latestRelease(ctx context.Context) (*Release, error) {
	rel, apiErr := c.apiRelease(ctx, "/repos/"+OfficialRepo+"/releases/latest", false)
	if apiErr == nil {
		return rel, nil
	}
	if CodeOf(apiErr) == CodeInvalidArgument {
		return nil, apiErr
	}
	tag, redirErr := c.latestTagByRedirect(ctx)
	if redirErr == nil {
		return tag, nil
	}
	// 两条路都不通：以 API 的原因为主（它更具体），带上退路的结论
	return nil, &Error{Code: CodeOf(apiErr), Message: apiErr.Error() + "；退路（github.com 的最新发布页）也不通：" + redirErr.Error(), Err: apiErr}
}

// releaseByVersion 取指定版本的发布（用来拿附件 digest 与大小）；版本不存在报 version_not_found。
func (c Config) releaseByVersion(ctx context.Context, version string) (*Release, error) {
	return c.apiRelease(ctx, "/repos/"+OfficialRepo+"/releases/tags/v"+url.PathEscape(version), true)
}

func (c Config) apiRelease(ctx context.Context, path string, allowPre bool) (*Release, error) {
	full := strings.TrimRight(c.APIBase, "/") + path
	if err := c.checkScheme(full); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.APITimeout)
	defer cancel()
	req, err := c.newRequest(ctx, http.MethodGet, full)
	if err != nil {
		return nil, errf(CodeInvalidArgument, "官方发布接口的地址不合法")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := c.newClient(kindOfficial).Do(req)
	if err != nil {
		return nil, c.netError(err, "查询官方发布接口")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusNotFound:
		return nil, errf(CodeVersionNotFound, "官方发布里没有这个版本")
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		if resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.StatusCode == http.StatusTooManyRequests {
			return nil, errf(CodeRateLimited, "GitHub 接口的匿名访问限额用完了（每个 IP 每小时 60 次）%s", resetHint(resp.Header, c.now()))
		}
		return nil, errf(CodeNoNetwork, "查询官方发布接口被拒绝（HTTP %d）", resp.StatusCode)
	default:
		return nil, errf(CodeNoNetwork, "查询官方发布接口失败（HTTP %d）", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBody+1))
	if err != nil {
		return nil, c.netError(err, "读取官方发布接口的响应")
	}
	if len(body) > maxJSONBody {
		return nil, errf(CodeBadPackage, "官方发布接口的响应过大，不像一份发布说明")
	}
	var ar apiRelease
	if err := json.Unmarshal(body, &ar); err != nil {
		return nil, errf(CodeBadPackage, "官方发布接口的响应不是预期的 JSON")
	}
	if ar.Draft || (ar.Prerelease && !allowPre) {
		return nil, errf(CodeVersionNotFound, "官方发布里没有这个版本的正式发布")
	}
	version, err := NormalizeVersion(ar.TagName)
	if err != nil {
		return nil, errf(CodeBadPackage, "官方发布的标签 %q 不是 X.Y.Z 的写法，不认识", clipText(ar.TagName, 40))
	}
	rel := &Release{Tag: ar.TagName, Version: version, Assets: map[string]Asset{}, Via: "api"}
	for _, a := range ar.Assets {
		rel.Assets[a.Name] = Asset{Name: a.Name, Size: a.Size, Digest: a.Digest, URL: a.BrowserDownloadURL}
	}
	return rel, nil
}

func resetHint(h http.Header, now time.Time) string {
	if v := h.Get("X-RateLimit-Reset"); v != "" {
		if sec, err := strconv.ParseInt(v, 10, 64); err == nil && sec > 0 {
			return fmt.Sprintf("，约 %d 分钟后恢复", maxInt(1, int((sec-now.Unix())/60)))
		}
	}
	return ""
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clipText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// latestTagByRedirect：GET <ReleaseBase>/latest，不跟随重定向，从 Location 里取 /releases/tag/vX.Y.Z。
func (c Config) latestTagByRedirect(ctx context.Context) (*Release, error) {
	full := strings.TrimRight(c.ReleaseBase, "/") + "/latest"
	if err := c.checkScheme(full); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.APITimeout)
	defer cancel()
	req, err := c.newRequest(ctx, http.MethodGet, full)
	if err != nil {
		return nil, errf(CodeInvalidArgument, "官方最新发布页的地址不合法")
	}
	client := c.newClient(kindOfficial)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, c.netError(err, "查询官方最新发布页")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	loc := resp.Header.Get("Location")
	if resp.StatusCode < 300 || resp.StatusCode >= 400 || loc == "" {
		return nil, errf(CodeNoNetwork, "官方最新发布页没有给出跳转（HTTP %d）", resp.StatusCode)
	}
	lu, err := resp.Request.URL.Parse(loc)
	if err != nil {
		return nil, errf(CodeBadPackage, "官方最新发布页的跳转地址不合法")
	}
	if !hostAllowed(c.OfficialHosts, lu.Hostname()) {
		return nil, errf(CodeBadPackage, "官方最新发布页跳到了不在白名单里的主机 %s", lu.Hostname())
	}
	idx := strings.LastIndex(lu.Path, "/releases/tag/")
	if idx < 0 {
		return nil, errf(CodeBadPackage, "官方最新发布页的跳转地址里没有版本标签")
	}
	tag := lu.Path[idx+len("/releases/tag/"):]
	version, err := NormalizeVersion(tag)
	if err != nil {
		return nil, errf(CodeBadPackage, "官方最新发布的标签 %q 不是 X.Y.Z 的写法，不认识", clipText(tag, 40))
	}
	return &Release{Tag: tag, Version: version, Assets: map[string]Asset{}, Via: "redirect"}, nil
}
