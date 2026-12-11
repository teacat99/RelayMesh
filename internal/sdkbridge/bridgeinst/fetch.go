package bridgeinst

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// source 是一个下载候选：官方，或一个镜像（前缀 + 原始地址）。
type source struct {
	Name   string
	Prefix string // 官方为空
	Kind   sourceKind
}

func (s source) url(official string) string {
	if s.Prefix == "" {
		return official
	}
	return s.Prefix + official
}

// sources 按用户的选择列出候选：auto（默认）= 官方 + 全部镜像，github = 只官方，其它名字 = 只那个镜像。
func (c Config) sources(selection string) ([]source, error) {
	sel := lowerTrim(selection)
	official := source{Name: officialSourceName, Kind: kindOfficial}
	var mirrors []source
	for _, m := range c.Mirrors {
		mirrors = append(mirrors, source{Name: m.Name, Prefix: m.Prefix, Kind: kindMirror})
	}
	switch sel {
	case "", "auto":
		return append([]source{official}, mirrors...), nil
	case officialSourceName:
		return []source{official}, nil
	}
	for _, m := range mirrors {
		if strings.EqualFold(m.Name, selection) {
			return []source{m}, nil
		}
	}
	return nil, errf(CodeInvalidArgument, "没有叫 %q 的下载源：可选 auto、%s%s", selection, officialSourceName, mirrorNamesHint(mirrors))
}

func mirrorNamesHint(ms []source) string {
	var n []string
	for _, m := range ms {
		n = append(n, m.Name)
	}
	if len(n) == 0 {
		return "（还没有配置镜像）"
	}
	return "、" + strings.Join(n, "、")
}

// ProbeResult 是一个下载源的探测结果（check --probe 与安装前的择源都用它）。
type ProbeResult struct {
	Source  string `json:"source"`
	OK      bool   `json:"ok"`
	Millis  int64  `json:"latency_ms,omitempty"`
	Size    int64  `json:"size,omitempty"`
	Message string `json:"message,omitempty"`
}

// probeOne 对一个源发 Range: bytes=0-0 的请求：206（或 200）且总长与已知大小一致才算可用。
func (c Config) probeOne(ctx context.Context, s source, officialURL string, wantSize int64) ProbeResult {
	res := ProbeResult{Source: s.Name}
	t0 := time.Now()
	ctx, cancel := context.WithTimeout(ctx, c.ProbeTimeout)
	defer cancel()
	full := s.url(officialURL)
	if err := c.checkScheme(full); err != nil {
		res.Message = err.Error()
		return res
	}
	req, err := c.newRequest(ctx, http.MethodGet, full)
	if err != nil {
		res.Message = "地址不合法"
		return res
	}
	req.Header.Set("Range", "bytes=0-0")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := c.newClient(s.Kind).Do(req)
	if err != nil {
		res.Message = c.probeMessage(err)
		return res
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64))
	res.Millis = time.Since(t0).Milliseconds()
	var total int64
	switch resp.StatusCode {
	case http.StatusPartialContent:
		total = contentRangeTotal(resp.Header.Get("Content-Range"))
	case http.StatusOK:
		total = resp.ContentLength
	default:
		res.Message = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return res
	}
	if total > 0 {
		res.Size = total
		if total > c.MaxArchive {
			res.Message = fmt.Sprintf("文件 %d 字节，超过上限", total)
			return res
		}
		if wantSize > 0 && total != wantSize {
			res.Message = fmt.Sprintf("大小不符（%d，应为 %d）", total, wantSize)
			return res
		}
	}
	res.OK = true
	return res
}

func (c Config) probeMessage(err error) string {
	if isTimeout(err) {
		return "超时"
	}
	var ne *Error
	if errors.As(err, &ne) {
		return ne.Message
	}
	e := c.netError(err, "探测")
	return c.Out.red.Scrub(e.Error())
}

// contentRangeTotal 解析 "bytes 0-0/12345" 里的总长；认不出返回 0。
func contentRangeTotal(h string) int64 {
	i := strings.LastIndex(h, "/")
	if i < 0 {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(h[i+1:]), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// contentRangeStart 解析 "bytes 100-199/300" 里的起点；认不出返回 -1。
func contentRangeStart(h string) int64 {
	h = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(h), "bytes"))
	dash := strings.Index(h, "-")
	if dash < 0 {
		return -1
	}
	n, err := strconv.ParseInt(strings.TrimSpace(h[:dash]), 10, 64)
	if err != nil || n < 0 {
		return -1
	}
	return n
}

// probeAll 并行探测全部候选，等到都有结果（每个最多 ProbeTimeout）；结果顺序与候选顺序一致。
func (c Config) probeAll(ctx context.Context, srcs []source, officialURL string, wantSize int64) []ProbeResult {
	out := make([]ProbeResult, len(srcs))
	var wg sync.WaitGroup
	for i, s := range srcs {
		wg.Add(1)
		go func(i int, s source) {
			defer wg.Done()
			out[i] = c.probeOne(ctx, s, officialURL, wantSize)
		}(i, s)
	}
	wg.Wait()
	return out
}

// pickOrder 并行探测，谁先成功用谁（其余探测随即取消）；返回下载的尝试顺序：先成功的那个，再按原顺序排其余候选。
// 全都不可用时返回原顺序（探测可能是误判，比如服务器不认 Range；真下载会给出确切的失败原因）。
func (c Config) pickOrder(ctx context.Context, srcs []source, officialURL string, wantSize int64, preferred string) ([]source, []ProbeResult) {
	if len(srcs) == 1 {
		return srcs, nil
	}
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type item struct {
		i int
		r ProbeResult
	}
	ch := make(chan item, len(srcs))
	for i, s := range srcs {
		go func(i int, s source) { ch <- item{i, c.probeOne(pctx, s, officialURL, wantSize)} }(i, s)
	}
	results := make([]ProbeResult, len(srcs))
	have := make([]bool, len(srcs))
	winner := -1
	for n := 0; n < len(srcs); n++ {
		it := <-ch
		results[it.i], have[it.i] = it.r, true
		if it.r.OK && winner < 0 {
			winner = it.i
			cancel() // 其余探测不用等了
			break
		}
	}
	for i := range results {
		if !have[i] {
			results[i] = ProbeResult{Source: srcs[i].Name, Message: "已有更快的源，没等它"}
		}
	}
	order := make([]source, 0, len(srcs))
	if winner >= 0 {
		order = append(order, srcs[winner])
	}
	rest := make([]source, 0, len(srcs))
	for i, s := range srcs {
		if i != winner {
			rest = append(rest, s)
		}
	}
	// 上次成功的源在其余候选里排前
	for i, s := range rest {
		if s.Name == preferred && i > 0 {
			rest[0], rest[i] = rest[i], rest[0]
			break
		}
	}
	return append(order, rest...), results
}

// partState 记录断点文件属于哪个源与哪个 ETag：只有同源且 ETag 没变才续传。
type partState struct {
	source string
	etag   string
}

// download 把一个源上的压缩包下载（或续传）到 part。成功返回 nil；失败返回带码的错误。
// 完整性不在这里判断（哈希在调用方核对）；这里只管：大小上限、停滞检测、重定向白名单、续传的一致性。
func (c Config) download(ctx context.Context, s source, officialURL, part string, st *partState, wantSize int64, progress func(done, total int64)) error {
	full := s.url(officialURL)
	if err := c.checkScheme(full); err != nil {
		return err
	}
	var offset int64
	if fi, err := os.Stat(part); err == nil && fi.Size() > 0 && st.source == s.Name && st.etag != "" {
		offset = fi.Size()
	}
	attemptCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := time.AfterFunc(c.StallTimeout, cancel)
	defer stall.Stop()

	req, err := c.newRequest(attemptCtx, http.MethodGet, full)
	if err != nil {
		return errf(CodeInvalidArgument, "下载地址不合法")
	}
	req.Header.Set("Accept-Encoding", "identity")
	if offset > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(offset, 10)+"-")
		req.Header.Set("If-Range", st.etag)
	}
	resp, err := c.newClient(s.Kind).Do(req)
	if err != nil {
		return c.downloadNetError(err, s, ctx, attemptCtx)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		offset = 0 // 服务器没理 Range（或这是第一次）：从头来
	case http.StatusPartialContent:
		if offset == 0 || contentRangeStart(resp.Header.Get("Content-Range")) != offset {
			offset = 0
			_ = os.Remove(part)
			return errf(CodeNoNetwork, "从 %s 续传时对方给出了意料之外的范围，放弃这一段", s.Name)
		}
	default:
		return errf(CodeNoNetwork, "从 %s 下载失败（HTTP %d）", s.Name, resp.StatusCode)
	}

	total := resp.ContentLength
	if resp.StatusCode == http.StatusPartialContent {
		total = contentRangeTotal(resp.Header.Get("Content-Range"))
	}
	if total > c.MaxArchive {
		return errf(CodeTooLarge, "%s 给出的文件有 %d MB，超过 %d MB 的上限，不下载", s.Name, total>>20, c.MaxArchive>>20)
	}
	if wantSize > 0 && total > 0 && total != wantSize {
		return errf(CodeBadPackage, "%s 给出的文件大小是 %d 字节，应为 %d 字节", s.Name, total, wantSize)
	}
	st.source, st.etag = s.Name, resp.Header.Get("ETag")

	flags := os.O_WRONLY | os.O_CREATE
	if offset == 0 {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_APPEND
	}
	f, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return wrapf(CodeLocalIO, err, "写下载临时文件失败：%v", err)
	}
	defer f.Close()

	done := offset
	buf := make([]byte, 256<<10)
	limit := c.MaxArchive
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			stall.Reset(c.StallTimeout)
			if done+int64(n) > limit {
				return errf(CodeTooLarge, "%s 的文件超过 %d MB 的上限，停止下载", s.Name, limit>>20)
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return wrapf(CodeLocalIO, werr, "写下载临时文件失败：%v", werr)
			}
			done += int64(n)
			if progress != nil {
				progress(done, total)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return c.downloadNetError(rerr, s, ctx, attemptCtx)
		}
	}
	if total > 0 && done != total {
		return errf(CodeNoNetwork, "从 %s 下载中断：只收到 %d / %d 字节", s.Name, done, total)
	}
	if err := f.Sync(); err != nil {
		return wrapf(CodeLocalIO, err, "写下载临时文件失败：%v", err)
	}
	return nil
}

// downloadNetError 把下载中的网络错误翻成人话：区分「整体超时 / 被取消」「停滞」与一般网络错误。
func (c Config) downloadNetError(err error, s source, parent, attempt context.Context) error {
	switch {
	case parent.Err() != nil:
		if errors.Is(parent.Err(), context.DeadlineExceeded) {
			return errf(CodeNoNetwork, "下载总时间超过限制，放弃（%s）", s.Name)
		}
		return wrapf(CodeNoNetwork, err, "下载被取消")
	case attempt.Err() != nil:
		return errf(CodeNoNetwork, "从 %s 下载超过 %d 秒没有进展，当作断了", s.Name, int(c.StallTimeout/time.Second))
	}
	return c.netError(err, "从 "+s.Name+" 下载")
}
