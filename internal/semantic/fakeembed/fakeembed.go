// Package fakeembed 是测试用的「假嵌入服务」：一个本机的 OpenAI 兼容 /embeddings 端点，
// 用确定性的「概念词典 + 字符 n-gram 哈希」造向量，使近义词在向量上相近、而词法完全不命中——
// 这样才能验证「语义检索」真的比词法多找到了东西。它只被测试引用，不会进入任何生产代码路径。
package fakeembed

import (
	"encoding/json"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"
	"unicode"
)

// DefaultConcepts 是内置的概念词典：同一组里的词在向量上几乎一样（互为近义词）。
var DefaultConcepts = [][]string{
	{"汽车", "轿车", "机动车", "车辆", "car", "automobile", "vehicle"},
	{"保养", "维修", "养护", "检修", "maintenance", "repair"},
	{"数据库", "存储", "库表", "database", "storage"},
	{"备份", "转储", "归档", "backup", "dump"},
	{"登录", "鉴权", "认证", "login", "authentication"},
	{"令牌", "凭证", "口令", "token", "credential"},
	{"发布", "上线", "部署", "release", "deploy"},
	{"回滚", "撤销", "还原", "rollback", "revert"},
	{"会议", "评审", "讨论", "meeting", "review"},
	{"预算", "费用", "成本", "budget", "cost"},
	{"猫", "小猫", "猫咪", "cat", "kitten"},
	{"狗", "小狗", "犬", "dog", "puppy"},
}

// Options 创建假服务的参数。
type Options struct {
	Concepts [][]string // 空 = DefaultConcepts
}

// Server 是一个假嵌入服务。
type Server struct {
	*httptest.Server
	concepts map[string]int
	nConcept int

	mu           sync.Mutex
	requests     int
	batches      [][]string
	auth         []string
	failStatus   int
	failLeft     int // >0：还要失败几次；<0：一直失败；0：不失败
	rejectSub    string
	dimsOverride int
	delay        time.Duration
}

// New 启动一个假服务（调用方负责 Close）。基础地址是 URL + "/v1"。
func New(o Options) *Server {
	groups := o.Concepts
	if len(groups) == 0 {
		groups = DefaultConcepts
	}
	s := &Server{concepts: map[string]int{}, nConcept: len(groups)}
	for i, g := range groups {
		for _, w := range g {
			s.concepts[strings.ToLower(w)] = i
		}
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

// BaseURL 是填进配置的服务地址（到 /v1 为止）。
func (s *Server) BaseURL() string { return s.URL + "/v1" }

// Requests 返回收到的请求总数。
func (s *Server) Requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// Inputs 按收到的顺序返回所有送来嵌入的文本（每条一项）。
func (s *Server) Inputs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, b := range s.batches {
		out = append(out, b...)
	}
	return out
}

// Batches 返回每个请求带来的文本列表。
func (s *Server) Batches() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][]string, len(s.batches))
	for i, b := range s.batches {
		out[i] = append([]string(nil), b...)
	}
	return out
}

// Auths 返回每个请求的 Authorization 头（测试检查「密钥没有出现在别处」时用）。
func (s *Server) Auths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.auth...)
}

// Reset 清空记录。
func (s *Server) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests, s.batches, s.auth = 0, nil, nil
}

// FailWith 让接下来 n 个请求都用 status 应答（n < 0 = 一直失败；status 为 0 = 恢复正常）。
func (s *Server) FailWith(status, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failStatus, s.failLeft = status, n
}

// RejectContaining 让「任何输入含 sub」的请求都以 400 应答（模拟内容安全拦截）；空串 = 取消。
func (s *Server) RejectContaining(sub string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejectSub = sub
}

// OverrideDimensions 让服务返回指定维度（模拟提供商悄悄换了维度）；0 = 按请求。
func (s *Server) OverrideDimensions(d int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dimsOverride = d
}

// SetDelay 让每个请求先睡一会儿再应答。
func (s *Server) SetDelay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delay = d
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body struct {
		Input      []string `json:"input"`
		Dimensions int      `json:"dimensions"`
	}
	_ = json.Unmarshal(raw, &body)

	s.mu.Lock()
	s.requests++
	s.batches = append(s.batches, append([]string(nil), body.Input...))
	s.auth = append(s.auth, r.Header.Get("Authorization"))
	status := 0
	if s.failLeft != 0 && s.failStatus != 0 {
		status = s.failStatus
		if s.failLeft > 0 {
			s.failLeft--
		}
	}
	reject := s.rejectSub
	dimsOverride := s.dimsOverride
	delay := s.delay
	s.mu.Unlock()

	if delay > 0 {
		time.Sleep(delay)
	}
	w.Header().Set("Content-Type", "application/json")
	if status != 0 {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": "injected failure"}})
		return
	}
	if reject != "" {
		for _, in := range body.Input {
			if strings.Contains(in, reject) {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": "data inspection failed"}})
				return
			}
		}
	}
	dims := body.Dimensions
	if dims <= 0 {
		dims = 1024
	}
	if dimsOverride > 0 {
		dims = dimsOverride
	}
	data := make([]map[string]any, 0, len(body.Input))
	tokens := 0
	for i, in := range body.Input {
		tokens += len([]rune(in))
		data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": s.Embed(in, dims)})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"object": "list", "model": "fake-model", "data": data,
		"usage": map[string]any{"prompt_tokens": tokens, "total_tokens": tokens},
	})
}

// Embed 是确定性的假嵌入：概念命中占据前 nConcept 维，字符 1-gram / 2-gram 带符号哈希占据其余维（权重很小）。
// 要求 dims > 概念数 + 8。
func (s *Server) Embed(text string, dims int) []float32 {
	v := make([]float64, dims)
	lower := strings.ToLower(text)
	// 概念：最长匹配的词典词（按子串扫描，中英文都适用）
	for term, id := range s.concepts {
		if id < dims && strings.Contains(lower, term) {
			v[id] += 1
		}
	}
	rest := dims - s.nConcept
	if rest < 1 {
		rest = 1
	}
	// n-gram 哈希用「带符号」的累加：不相干的文本之间期望余弦为 0（和真实模型一样没有正的基线相似度），
	// 共享 n-gram 的文本之间才会有正相似。
	add := func(gram string, w float64) {
		h := hash32(gram)
		sign := 1.0
		if (h>>16)&1 == 1 {
			sign = -1
		}
		v[s.nConcept%dims+int(h%uint32(rest))] += sign * w
	}
	var prev rune
	for _, r := range lower {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			prev = 0
			continue
		}
		add(string(r), 0.05)
		if prev != 0 {
			add(string([]rune{prev, r}), 0.08)
		}
		prev = r
	}
	var n float64
	for _, x := range v {
		n += x * x
	}
	if n == 0 {
		v[0] = 1
		n = 1
	}
	n = math.Sqrt(n)
	out := make([]float32, dims)
	for i, x := range v {
		out[i] = float32(x / n)
	}
	return out
}

func hash32(s string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return h.Sum32()
}
