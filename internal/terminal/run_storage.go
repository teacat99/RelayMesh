package terminal

import (
	"context"
	"sync"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/recordkey"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// runUsageTTL 是占用概况的缓存时长：设置页会轮询 /status，没必要每次都数一遍库。
const runUsageTTL = 30 * time.Second

// runUsageCache 缓存 Store.TerminalRunUsage 的结果。
type runUsageCache struct {
	mu  sync.Mutex
	at  time.Time
	val store.TerminalRunUsage
	ok  bool
}

// reset 让缓存立刻失效：清理了记录、切换了加密开关之后，设置页要看到的是新数字，而不是 30 秒前的。
func (c *runUsageCache) reset() {
	c.mu.Lock()
	c.ok = false
	c.mu.Unlock()
}

// get 返回占用概况；缓存过期就重新统计。统计失败时给出旧值（没有旧值则 ok=false），一次失败不会把缓存冲掉。
func (c *runUsageCache) get(ctx context.Context, st *store.Store, now time.Time) (store.TerminalRunUsage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ok && now.Sub(c.at) < runUsageTTL {
		return c.val, true
	}
	u, err := st.TerminalRunUsage(ctx)
	if err != nil {
		return c.val, c.ok
	}
	c.val, c.at, c.ok = u, now, true
	return u, true
}

// RunStorageView 是模型运行记录的「存储与保护」概况，供设置页只读展示（#329）。
// 条数上限与密钥来自环境变量（RELAYMESH_TERMINAL_RUN_MAX / RELAYMESH_RECORD_KEY）与数据库统计；
// 加密开关的默认值来自 RELAYMESH_RECORD_ENCRYPT，也可以在界面里覆盖（#363，见 Encryption.Overridden）。
type RunStorageView struct {
	// RunMax 是运行记录总条数上限，0 表示不限。
	RunMax int `json:"run_max"`
	// Usage 是库里的条数、进行中条数、已加密条数与最早一条的时间；统计失败时缺省。
	Usage *store.TerminalRunUsage `json:"usage,omitempty"`
	// Encryption 是文本列加密的开关、密钥状态与指纹（不含密钥本身）。
	Encryption recordkey.Status `json:"encryption"`
	// Hosts 是主机一侧的加密覆盖情况（第 2 期）：只在 Hub 要求主机加密新记录（开关开着且密钥可用）时返回。
	Hosts *RecEncCoverage `json:"hosts,omitempty"`
}

// RecEncCoverage 汇总在线主机里有多少已经在加密新记录。Hub 把公钥下发给每台主机，但只有升级过的 Agent 认得它；
// 没升级的主机照旧写明文，这里把数量如实摆出来，让人知道还有哪些主机没被保护到（升级之后自动加密，不需要任何设置）。
type RecEncCoverage struct {
	// Online 是在线且已启用的主机数。
	Online int `json:"online"`
	// Enabled 是其中记录引擎支持加密、已按 Hub 公钥加密新记录的主机数。
	Enabled int `json:"enabled"`
	// Unsupported 是其中还没升级（记录引擎不认识加密策略）、新记录仍是明文的主机数。
	Unsupported int `json:"unsupported"`
}

// runStorageView 汇总当前的运行记录存储与保护状态。
func (h *Hub) runStorageView(ctx context.Context) *RunStorageView {
	v := &RunStorageView{RunMax: h.opts.RunMax, Encryption: h.opts.RecordKeeper.Status()}
	if u, ok := h.runUsage.get(ctx, h.store, h.now()); ok {
		v.Usage = &u
	}
	if h.opts.RecordKeeper.Active() {
		cov := &RecEncCoverage{}
		for _, a := range h.snapshotAgents() {
			if !a.isEnabled() {
				continue
			}
			cov.Online++
			if a.hasHolderCap(termproto.HolderCapRecEnc) {
				cov.Enabled++
			} else {
				cov.Unsupported++
			}
		}
		v.Hosts = cov
	}
	return v
}
