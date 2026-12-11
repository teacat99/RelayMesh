package fakebridge

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	svcControl = "SdkBridgeControlService"
	svcAgent   = "SdkAgentService"
	svcCursor  = "SdkCursorService"

	maxRequestBody = 8 << 20
)

// reqLog 是追加写的请求日志（每行一个 JSON）；路径为空时什么都不写。
type reqLog struct {
	mu  sync.Mutex
	f   *os.File
	seq int
	pid int
}

func openLog(path string) (*reqLog, error) {
	l := &reqLog{pid: os.Getpid()}
	if path == "" {
		return l, nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("fakebridge: 打开请求日志失败：%w", err)
	}
	l.f = f
	return l, nil
}

func (l *reqLog) add(kind string, fields map[string]any) {
	if l == nil || l.f == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	rec := map[string]any{"seq": l.seq, "pid": l.pid, "kind": kind, "tsNano": time.Now().UnixNano()}
	for k, v := range fields {
		rec[k] = v
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	_, _ = l.f.Write(append(b, '\n'))
}

func (l *reqLog) close() {
	if l != nil && l.f != nil {
		_ = l.f.Close()
	}
}

// redactURL 抹掉地址里的账号密码、查询串与片段（令牌常放在那里，例如 RelayMesh 自己的 MCP 地址就是 ?token=…），
// 只留协议、主机与路径；查询串与片段只留长度。解析不了的整条抹掉。
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Sprintf("<unparsable url len=%d>", len(raw))
	}
	var b strings.Builder
	b.WriteString(u.Scheme + "://")
	if u.User != nil {
		b.WriteString("<redacted>@")
	}
	b.WriteString(u.Host + u.EscapedPath())
	if u.RawQuery != "" {
		fmt.Fprintf(&b, "?<redacted len=%d>", len(u.RawQuery))
	}
	if u.Fragment != "" {
		fmt.Fprintf(&b, "#<redacted len=%d>", len(u.Fragment))
	}
	return b.String()
}

// redactBody 抹掉请求体里的机密再写日志：apiKey 只留长度；env / headers 的值只留长度；url 去掉账号密码、查询串与片段。
// 日志只是测试要看的东西，绝不能成为使用者真实凭据的落点（实验里垫片读到过真实的 mcp.json）。
func redactBody(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			switch {
			case k == "apiKey" || k == "api_key":
				if s, ok := val.(string); ok {
					out[k] = fmt.Sprintf("<set len=%d>", len(s))
					continue
				}
			case k == "url":
				if s, ok := val.(string); ok {
					out[k] = redactURL(s)
					continue
				}
			case k == "env" || k == "headers":
				if m, ok := val.(map[string]any); ok {
					red := make(map[string]any, len(m))
					for name, x := range m {
						s, _ := x.(string)
						red[name] = fmt.Sprintf("<redacted len=%d>", len(s))
					}
					out[k] = red
					continue
				}
			}
			out[k] = redactBody(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = redactBody(t[i])
		}
		return out
	}
	return v
}

type agentRec struct {
	AgentID      string `json:"agentId"`
	Name         string `json:"name,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	Model        string `json:"model,omitempty"`
	CreatedAt    string `json:"createdAt"`
	LastModified string `json:"lastModified"`
	Archived     bool   `json:"archived,omitempty"`
}

// event 是运行日志里的一条：偏移是 1 起的序号（字符串，和真桥一样是不透明的）。
// raw 非空时整帧原样发出（不加 offset），用来演怪帧。
type event struct {
	offset string
	body   map[string]any
	raw    []byte
}

// run 是一次运行：事件日志是持久的（Send 与 ObserveRun 都从这里读），所以断流后能从头重放。
type run struct {
	id, agentID, prompt string

	mu       sync.Mutex
	cond     *sync.Cond
	events   []event
	finished bool
	cutAt    int // >= 0：Send 流在发完这么多条事件后断开
	cutErr   *ErrSpec

	cancelCh   chan struct{}
	cancelOnce sync.Once
}

func newRun(id, agentID, prompt string) *run {
	r := &run{id: id, agentID: agentID, prompt: prompt, cutAt: -1, cancelCh: make(chan struct{})}
	r.cond = sync.NewCond(&r.mu)
	return r
}

func (r *run) publish(body map[string]any) {
	r.mu.Lock()
	r.events = append(r.events, event{offset: strconv.Itoa(len(r.events) + 1), body: body})
	r.mu.Unlock()
	r.cond.Broadcast()
}

// publishRaw 追加一条原样发出的帧（可以是坏 JSON）。
func (r *run) publishRaw(raw string) {
	r.mu.Lock()
	r.events = append(r.events, event{offset: strconv.Itoa(len(r.events) + 1), raw: []byte(raw)})
	r.mu.Unlock()
	r.cond.Broadcast()
}

func (r *run) setCut(err *ErrSpec) {
	r.mu.Lock()
	if r.cutAt < 0 {
		r.cutAt = len(r.events)
		r.cutErr = err
	}
	r.mu.Unlock()
	r.cond.Broadcast()
}

func (r *run) cancel() { r.cancelOnce.Do(func() { close(r.cancelCh) }) }

func (r *run) isFinished() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.finished
}

func (r *run) finish(spec ResultSpec) {
	name := strings.ToUpper(strings.TrimSpace(spec.Status))
	if name == "" {
		name = "FINISHED"
	}
	status := "RUN_LIFECYCLE_STATUS_" + name
	res := map[string]any{"runId": r.id, "agentId": r.agentID, "status": status, "result": spec.Text}
	if spec.DurationMs > 0 {
		res["durationMs"] = strconv.FormatInt(spec.DurationMs, 10)
	}
	if spec.ErrorCode != "" {
		res["errorCode"] = spec.ErrorCode
	}
	if spec.ErrorMessage != "" {
		res["errorMessage"] = spec.ErrorMessage
	}
	if spec.RequestID != "" {
		res["requestId"] = spec.RequestID
	}
	if spec.InputTokens > 0 || spec.OutputTokens > 0 {
		res["usage"] = map[string]any{
			"inputTokens":  strconv.FormatInt(spec.InputTokens, 10),
			"outputTokens": strconv.FormatInt(spec.OutputTokens, 10),
			"totalTokens":  strconv.FormatInt(spec.InputTokens+spec.OutputTokens, 10),
		}
	}
	top := map[string]any{"agentId": r.agentID, "runId": r.id, "status": status, "result": res}
	if spec.ErrorCode != "" {
		top["errorCode"] = spec.ErrorCode
	}
	r.mu.Lock()
	r.events = append(r.events,
		event{offset: strconv.Itoa(len(r.events) + 1), body: map[string]any{"result": top}},
		event{offset: strconv.Itoa(len(r.events) + 2), body: map[string]any{"done": map[string]any{"runId": r.id, "agentId": r.agentID}}},
	)
	r.finished = true
	r.mu.Unlock()
	r.cond.Broadcast()
}

// Server 是假桥的 HTTP 处理器与状态。
type Server struct {
	sc        Scenario
	token     string
	log       *reqLog
	workspace string
	stateRoot string
	tokenDir  string // readyJSON 在 TMPDIR 下建的令牌目录；正常退出时删掉（像真桥），崩溃（Crash）时不删

	mu       sync.Mutex
	agents   []agentRec
	runs     map[string]*run
	runSeq   int
	ballast  [][]byte
	shutdown chan struct{}
	downOnce sync.Once
}

func newServer(sc Scenario, token string, log *reqLog, workspace, stateRoot string) *Server {
	return &Server{sc: sc, token: token, log: log, workspace: workspace, stateRoot: stateRoot,
		runs: map[string]*run{}, shutdown: make(chan struct{})}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- 智能体持久化（跨桥进程保留，像真桥的本地存储）----

func (s *Server) agentsFile() string { return s.stateRoot + string(os.PathSeparator) + "agents.json" }

func (s *Server) loadAgents() {
	b, err := os.ReadFile(s.agentsFile())
	if err != nil {
		return
	}
	_ = json.Unmarshal(b, &s.agents)
}

// saveAgentsLocked 调用时必须持有 s.mu。
func (s *Server) saveAgentsLocked() {
	b, err := json.Marshal(s.agents)
	if err != nil {
		return
	}
	_ = os.WriteFile(s.agentsFile(), b, 0o600)
}

func (s *Server) findAgentLocked(id string) *agentRec {
	for i := range s.agents {
		if s.agents[i].AgentID == id {
			return &s.agents[i]
		}
	}
	return nil
}

// ---- HTTP ----

func httpStatusForCode(code string) int {
	switch code {
	case "invalid_argument", "failed_precondition", "out_of_range":
		return http.StatusBadRequest
	case "unauthenticated":
		return http.StatusUnauthorized
	case "permission_denied":
		return http.StatusForbidden
	case "not_found":
		return http.StatusNotFound
	case "already_exists", "aborted":
		return http.StatusConflict
	case "resource_exhausted":
		return http.StatusTooManyRequests
	case "unimplemented":
		return http.StatusNotImplemented
	case "unavailable":
		return http.StatusServiceUnavailable
	case "deadline_exceeded":
		return http.StatusGatewayTimeout
	}
	return http.StatusInternalServerError
}

func errBody(e ErrSpec) map[string]any {
	body := map[string]any{"code": e.Code}
	if e.Message != "" {
		body["message"] = e.Message
	}
	if e.SDKCode != "" || e.SDKMessage != "" || e.RequestID != "" || e.RetryAfter != "" {
		dbg := map[string]any{}
		if e.SDKCode != "" {
			dbg["sdkErrorCode"] = "SDK_ERROR_CODE_" + strings.TrimPrefix(strings.ToUpper(e.SDKCode), "SDK_ERROR_CODE_")
		}
		if e.SDKMessage != "" {
			dbg["message"] = e.SDKMessage
		}
		if e.RequestID != "" {
			dbg["requestId"] = e.RequestID
		}
		if e.RetryAfter != "" {
			dbg["retryAfter"] = e.RetryAfter
		}
		body["details"] = []any{map[string]any{"type": "sdk.v1.SdkErrorDetails", "debug": dbg}}
	}
	return body
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func writeErr(w http.ResponseWriter, e ErrSpec) {
	if e.Code == "" {
		e.Code = "internal"
	}
	writeJSON(w, httpStatusForCode(e.Code), errBody(e))
}

func writeFrame(w io.Writer, flags byte, payload []byte) error {
	var hdr [5]byte
	hdr[0] = flags
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

// readBody 读请求体：流式调用（connect+json）取第一个信封的载荷，一元调用取整个体。
func readBody(r *http.Request) ([]byte, error) {
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/connect+json") {
		var hdr [5]byte
		if _, err := io.ReadFull(r.Body, hdr[:]); err != nil {
			return nil, err
		}
		n := binary.BigEndian.Uint32(hdr[1:])
		if n > maxRequestBody {
			return nil, fmt.Errorf("请求帧过大")
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(r.Body, buf); err != nil {
			return nil, err
		}
		// 把剩下的读完（客户端半关闭后会有 EOF），免得断线检测失灵。
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
		return buf, nil
	}
	return io.ReadAll(io.LimitReader(r.Body, maxRequestBody))
}

// ServeHTTP 实现 http.Handler。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, rerr := readBody(r)
	if r.Method != http.MethodPost {
		writeErr(w, ErrSpec{Code: "unimplemented", Message: "只接受 POST"})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+s.token {
		writeErr(w, ErrSpec{Code: "unauthenticated", Message: "缺少或错误的 Bearer 令牌"})
		return
	}
	if rerr != nil {
		writeErr(w, ErrSpec{Code: "invalid_argument", Message: "读请求体失败：" + rerr.Error()})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/sdk.v1.")
	if path == r.URL.Path {
		writeErr(w, ErrSpec{Code: "unimplemented", Message: "未知路径 " + r.URL.Path})
		return
	}
	var req map[string]any
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			writeErr(w, ErrSpec{Code: "invalid_argument", Message: "请求体不是 JSON 对象"})
			return
		}
	}
	if req == nil {
		req = map[string]any{}
	}
	s.log.add("rpc", map[string]any{"method": path, "body": redactBody(req)})

	switch path {
	case svcControl + "/Ping":
		writeJSON(w, 200, map[string]any{"message": "pong"})
	case svcControl + "/GetVersion":
		writeJSON(w, 200, map[string]any{
			"bridgeVersion": s.sc.bridgeVersion(), "protocolVersion": s.sc.protocol(), "capabilities": s.sc.capabilities(),
		})
	case svcControl + "/Shutdown":
		writeJSON(w, 200, map[string]any{})
		if !s.sc.IgnoreShutdown {
			go func() {
				time.Sleep(40 * time.Millisecond)
				s.downOnce.Do(func() { close(s.shutdown) })
			}()
		}
	case svcCursor + "/Me":
		writeJSON(w, 200, map[string]any{"apiKeyName": "fake-key", "userEmail": "fake@example.test"})
	case svcCursor + "/ListModels":
		s.listModels(w)
	case svcAgent + "/CreateAgent":
		s.createAgent(w, req)
	case svcAgent + "/ResumeAgent":
		s.resumeAgent(w, req)
	case svcAgent + "/CloseAgent":
		writeJSON(w, 200, map[string]any{})
	case svcAgent + "/ListAgents":
		s.listAgents(w, req)
	case svcAgent + "/Send":
		s.send(w, r, req)
	case svcAgent + "/ObserveRun":
		s.observe(w, r, req)
	case svcAgent + "/CancelRun":
		s.cancelRun(w, req)
	default:
		writeErr(w, ErrSpec{Code: "unimplemented", Message: "假桥没有实现 " + path})
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func sub(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

func (s *Server) listModels(w http.ResponseWriter) {
	if s.sc.ModelsError != nil {
		writeErr(w, *s.sc.ModelsError)
		return
	}
	writeJSON(w, 200, map[string]any{"items": s.sc.models()})
}

func (s *Server) createAgent(w http.ResponseWriter, req map[string]any) {
	if s.sc.CreateError != nil {
		writeErr(w, *s.sc.CreateError)
		return
	}
	opts := sub(req, "options")
	model := sub(opts, "model")
	cwd := ""
	if local := sub(opts, "local"); local != nil {
		if arr, ok := local["cwd"].([]any); ok && len(arr) > 0 {
			cwd = str(arr[0])
		} else if c := str(local["cwd"]); c != "" {
			cwd = c
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rec := agentRec{AgentID: "agent-" + randHex(6), Name: str(opts["name"]), Cwd: cwd, Model: str(model["id"]), CreatedAt: now, LastModified: now}
	s.mu.Lock()
	s.agents = append(s.agents, rec)
	s.saveAgentsLocked()
	s.mu.Unlock()
	resp := map[string]any{"agentId": rec.AgentID}
	if s.sc.CreateNoID {
		delete(resp, "agentId") // 不合格的桥：创建成功却不说是谁
	}
	if model != nil {
		resp["model"] = model
	}
	writeJSON(w, 200, resp)
}

func (s *Server) resumeAgent(w http.ResponseWriter, req map[string]any) {
	if s.sc.ResumeError != nil {
		writeErr(w, *s.sc.ResumeError)
		return
	}
	id := str(req["agentId"])
	if id == "" {
		id = str(req["agent_id"])
	}
	s.mu.Lock()
	rec := s.findAgentLocked(id)
	if rec != nil {
		rec.LastModified = time.Now().UTC().Format(time.RFC3339Nano)
		s.saveAgentsLocked()
	}
	s.mu.Unlock()
	if rec == nil {
		writeErr(w, ErrSpec{Code: "not_found", Message: "agent not found", SDKCode: "AGENT_NOT_FOUND", SDKMessage: "Agent " + id + " was not found"})
		return
	}
	resp := map[string]any{"agentId": id}
	if model := sub(sub(req, "options"), "model"); model != nil {
		resp["model"] = model
	}
	writeJSON(w, 200, resp)
}

func (s *Server) listAgents(w http.ResponseWriter, req map[string]any) {
	if s.sc.ListError != nil {
		writeErr(w, *s.sc.ListError)
		return
	}
	opts := sub(req, "options")
	cwd := str(opts["cwd"])
	s.mu.Lock()
	list := make([]agentRec, 0, len(s.agents))
	for _, a := range s.agents {
		if cwd == "" || s.sc.ListIgnoresCwd || a.Cwd == cwd {
			list = append(list, a)
		}
	}
	s.mu.Unlock()
	sort.SliceStable(list, func(i, j int) bool { return list[i].LastModified > list[j].LastModified })
	items := make([]any, 0, len(list))
	for _, a := range list {
		item := map[string]any{"agentId": a.AgentID, "name": a.Name, "lastModified": a.LastModified, "createdAt": a.CreatedAt,
			"status": "AGENT_INFO_STATUS_FINISHED", "local": map[string]any{"cwd": a.Cwd}}
		if a.Archived {
			item["archived"] = true
		}
		items = append(items, item)
	}
	next := ""
	if page := s.sc.ListPageSize; page > 0 {
		start, _ := strconv.Atoi(str(opts["cursor"]))
		start = max(0, min(start, len(items)))
		end := start + page
		if end < len(items) {
			next = strconv.Itoa(end)
		} else {
			end = len(items)
		}
		items = items[start:end]
	}
	writeJSON(w, 200, map[string]any{"items": items, "nextCursor": next})
}

func (s *Server) cancelRun(w http.ResponseWriter, req map[string]any) {
	id := str(req["runId"])
	if id == "" {
		id = str(req["run_id"])
	}
	s.mu.Lock()
	r := s.runs[id]
	s.mu.Unlock()
	switch {
	case r == nil:
		writeErr(w, ErrSpec{Code: "not_found", Message: "run not found", SDKCode: "RUN_NOT_FOUND"})
	case r.isFinished():
		writeErr(w, ErrSpec{Code: "failed_precondition", Message: "run already finished", SDKCode: "RUN_NOT_CANCELLABLE"})
	default:
		r.cancel()
		writeJSON(w, 200, map[string]any{})
	}
}

func (s *Server) send(w http.ResponseWriter, hr *http.Request, req map[string]any) {
	id := str(req["agentId"])
	if id == "" {
		id = str(req["agent_id"])
	}
	s.mu.Lock()
	known := s.findAgentLocked(id) != nil
	s.mu.Unlock()
	if !known {
		writeErr(w, ErrSpec{Code: "not_found", Message: "agent not found", SDKCode: "AGENT_NOT_FOUND"})
		return
	}
	if s.sc.SendError != nil {
		writeErr(w, *s.sc.SendError)
		return
	}
	prompt := str(sub(req, "message")["text"])
	s.mu.Lock()
	s.runSeq++
	r := newRun(fmt.Sprintf("run-%03d-%s", s.runSeq, randHex(3)), id, prompt)
	s.runs[r.id] = r
	s.mu.Unlock()
	go s.runScript(r, s.sc.scriptFor(prompt))
	s.streamRun(w, hr, r, 0, true)
}

func (s *Server) observe(w http.ResponseWriter, hr *http.Request, req map[string]any) {
	id := str(req["runId"])
	if id == "" {
		id = str(req["run_id"])
	}
	s.mu.Lock()
	r := s.runs[id]
	s.mu.Unlock()
	if r == nil {
		writeErr(w, ErrSpec{Code: "not_found", Message: "run not found", SDKCode: "RUN_NOT_FOUND"})
		return
	}
	after := 0
	if v := str(req["afterOffset"]); v != "" {
		after, _ = strconv.Atoi(v)
	} else if v := str(req["after_offset"]); v != "" {
		after, _ = strconv.Atoi(v)
	}
	if s.sc.ObserveIgnoresAfterOffset {
		after = 0
	}
	s.streamRun(w, hr, r, after, false)
}

// streamRun 把运行日志从 after 之后推给调用方。honorCut 为真（Send 流）时遵守脚本里的断流点；ObserveRun 不受影响。
func (s *Server) streamRun(w http.ResponseWriter, hr *http.Request, r *run, after int, honorCut bool) {
	fl, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "application/connect+json")
	w.WriteHeader(http.StatusOK)
	flush := func() {
		if fl != nil {
			fl.Flush()
		}
	}
	flush()

	ctx := hr.Context()
	stop := make(chan struct{})
	defer close(stop)
	ka := time.Duration(s.sc.KeepaliveMs) * time.Millisecond
	go func() {
		var tick <-chan time.Time
		if ka > 0 {
			t := time.NewTicker(ka)
			defer t.Stop()
			tick = t.C
		}
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				r.cond.Broadcast()
				return
			case <-tick:
				r.cond.Broadcast()
			}
		}
	}()

	const (
		actStop = iota
		actCut
		actEvent
		actEnd
		actKeepalive
	)
	idx := after
	lastSent := time.Now()
	for {
		var (
			act    int
			ev     event
			cutErr *ErrSpec
		)
		r.mu.Lock()
		for {
			switch {
			case ctx.Err() != nil:
				act = actStop
			case honorCut && r.cutAt >= 0 && idx >= r.cutAt:
				act, cutErr = actCut, r.cutErr
			case idx < len(r.events):
				act, ev = actEvent, r.events[idx]
			case r.finished:
				act = actEnd
			case ka > 0 && time.Since(lastSent) >= ka:
				act = actKeepalive
			default:
				r.cond.Wait()
				continue
			}
			break
		}
		r.mu.Unlock()

		switch act {
		case actStop:
			return
		case actCut:
			if cutErr != nil {
				b, _ := json.Marshal(map[string]any{"error": errBody(*cutErr)})
				_ = writeFrame(w, 0x02, b)
				flush()
			}
			return
		case actEvent:
			b := ev.raw
			if b == nil {
				payload := make(map[string]any, len(ev.body)+1)
				for k, v := range ev.body {
					payload[k] = v
				}
				payload["offset"] = ev.offset
				b, _ = json.Marshal(payload)
			}
			if writeFrame(w, 0, b) != nil {
				return
			}
			flush()
			idx++
			lastSent = time.Now()
		case actEnd:
			if s.sc.HoldAfterDone {
				<-ctx.Done() // 不结束流：客户端得自己认 done 帧
				return
			}
			_ = writeFrame(w, 0x02, []byte("{}"))
			flush()
			return
		case actKeepalive:
			if writeFrame(w, 0, []byte("{}")) != nil {
				return
			}
			flush()
			lastSent = time.Now()
		}
	}
}

// runScript 按脚本演一次运行。
func (s *Server) runScript(r *run, steps []Step) {
	repl := strings.NewReplacer("{{agent}}", r.agentID, "{{run}}", r.id)
	for _, st := range steps {
		switch {
		case len(st.Emit) > 0:
			var body map[string]any
			if err := json.Unmarshal([]byte(repl.Replace(string(st.Emit))), &body); err == nil {
				r.publish(body)
			}
		case st.Raw != "":
			r.publishRaw(st.Raw)
		case st.EchoPrompt:
			r.publish(map[string]any{"sdkMessage": map[string]any{"type": "assistant", "message": map[string]any{
				"content": []any{map[string]any{"type": "text", "text": r.prompt}},
			}}})
		case st.SleepMs > 0:
			time.Sleep(time.Duration(st.SleepMs) * time.Millisecond)
		case st.Drop:
			r.setCut(nil)
		case st.ErrorEnd != nil:
			r.setCut(st.ErrorEnd)
		case st.WaitCancel:
			<-r.cancelCh
		case st.Result != nil:
			r.finish(*st.Result)
			return
		case st.Crash != 0:
			s.log.add("crash", map[string]any{"code": st.Crash})
			s.log.close()
			os.Exit(st.Crash)
		case st.AllocMB > 0:
			s.alloc(st.AllocMB)
		case len(st.Spawn) > 0:
			s.spawn(st.Spawn)
		case st.Hang:
			select {}
		}
	}
	r.finish(ResultSpec{})
}

// alloc 申请并触碰 mb MB 内存，一直持有到进程退出。
func (s *Server) alloc(mb int) {
	b := make([]byte, mb<<20)
	for i := 0; i < len(b); i += 4096 {
		b[i] = 1
	}
	s.mu.Lock()
	s.ballast = append(s.ballast, b)
	s.mu.Unlock()
	s.log.add("alloc", map[string]any{"mb": mb})
}

// spawn 起一个留在本进程组里的子进程，并把 pid 写进日志。
func (s *Server) spawn(args []string) {
	cmd := exec.Command(args[0], args[1:]...)
	if err := cmd.Start(); err != nil {
		s.log.add("spawn", map[string]any{"error": err.Error()})
		return
	}
	s.log.add("spawn", map[string]any{"childPid": cmd.Process.Pid})
	go func() { _ = cmd.Wait() }()
}
