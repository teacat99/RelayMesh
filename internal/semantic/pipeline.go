package semantic

import (
	"context"
	"errors"

	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// work 是一组里的一个待嵌入条目。
type work struct {
	it       todoItem
	built    Built
	existing model.EmbedEntry
	hasEx    bool
	vecs     []Vec
	missing  int
	failed   bool
	done     bool
	// capOnly：文本没变，重做只是因为单条上限提高了、要把当年被截断的后半部分补上。
	// 这种重做失败时不能丢掉原来已经嵌好的前半部分（见 finishWork）。
	capOnly bool
}

type jobRef struct {
	w   *work
	idx int
}

func entryOf(it todoItem, built Built, sig string) model.EmbedEntry {
	return model.EmbedEntry{
		Kind: it.Kind, Ref: it.Ref, FP: it.Info.FP, TextHash: built.TextHash, Sig: sig, State: "ok",
		Truncated: built.Truncated,
		// 记下切这个条目时生效的单条上限（Prepare 用的就是 DefaultParams）：上限以后提高时，据此只重做被截断的条目。
		ChunkCap:   DefaultParams.MaxChunks,
		WorkflowID: it.Info.WorkflowID, ProjectID: it.Info.ProjectID, ConversationID: it.Info.ConversationID,
	}
}

func metaOf(e model.EmbedEntry) Meta {
	return Meta{Kind: e.Kind, Ref: e.Ref, WorkflowID: e.WorkflowID, ProjectID: e.ProjectID, ConversationID: e.ConversationID, TextHash: e.TextHash}
}

// process 按组处理待办条目；返回落库的条目数。
func (c *Controller) process(ctx context.Context, ev *eval, pl *plan, gen uint64, bo *backoff) (int, error) {
	committed := 0
	items := pl.todo
	for off := 0; off < len(items); off += c.o.GroupSize {
		if err := ctx.Err(); err != nil {
			return committed, err
		}
		end := off + c.o.GroupSize
		if end > len(items) {
			end = len(items)
		}
		// 每组之前重新核对设置：暂停 / 关闭 / 密钥 / 勾选范围 / 签名的变化立刻生效
		cur, err := c.evaluate(ctx)
		if err != nil {
			return committed, err
		}
		if cur.state != "" {
			return committed, errStopped
		}
		if cur.sig != ev.sig {
			return committed, errConfigChanged
		}
		n, err := c.processGroup(ctx, cur, gen, pl, items[off:end], bo)
		committed += n
		c.mu.Lock()
		c.rt.done = end
		c.mu.Unlock()
		if err != nil {
			return committed, err
		}
	}
	return committed, nil
}

func (c *Controller) processGroup(ctx context.Context, ev *eval, gen uint64, pl *plan, items []todoItem, bo *backoff) (int, error) {
	// V2：外发前再按「真实归属」核对一次——必须仍在已勾选项目的范围内、未归档、未删除。
	scope, err := c.st.SemanticScopeUnion(ctx, ev.pids)
	if err != nil {
		return 0, err
	}
	keys := make([]store.SemanticKey, len(items))
	for i, it := range items {
		keys[i] = store.SemanticKey{Kind: it.Kind, Ref: it.Ref}
	}
	visible, err := c.st.SemanticVisible(ctx, scope, keys)
	if err != nil {
		return 0, err
	}
	// 同意范围是「已勾选项目 ∩ 允许的内容类型」：计划是更早算出来的，期间用户可能取消了某个内容类型，这里按最新设置再筛一遍。
	allowedKind := map[string]bool{}
	for _, k := range ev.run.Kinds {
		allowedKind[k] = true
	}

	dims := ev.cfg.Dimensions
	committed := 0
	var works []*work
	jobs := map[string][]jobRef{}
	texts := map[string]string{}
	var order []string

	for _, it := range items {
		t := visible[store.SemanticKeyOf(it.Kind, it.Ref)]
		if t == nil || !allowedKind[it.Kind] {
			continue // 已不在范围内 / 已归档 / 已删除 / 类型已取消：下一轮对账会当孤儿清掉
		}
		built := Prepare(t).Built
		ex, hasEx := pl.entries[it.Kind][it.Ref]
		entry := entryOf(it, built, ev.sig)

		switch {
		case built.Skipped:
			entry.State, entry.Sig = "skipped", ""
			if err := c.commitOrScopeErr(ctx, gen, entry, nil, nil, ex.Chunks); err != nil {
				return committed, err
			}
			committed++
			continue
		case hasEx && ex.State == "ok" && ex.Sig == ev.sig && ex.TextHash == built.TextHash && !entryCapStale(ex):
			// 源行变了、文本没变（比如只改了状态）：不外发，只更新版本戳。
			// 例外：当年被截断、现在单条上限更高的条目要补上后半部分，不能只当「版本戳变了」处理。
			if err := c.commitTouchOrScopeErr(ctx, gen, entry); err != nil {
				return committed, err
			}
			committed++
			continue
		}

		w := &work{it: it, built: built, existing: ex, hasEx: hasEx, vecs: make([]Vec, len(built.Chunks))}
		w.capOnly = hasEx && ex.State == "ok" && ex.Sig == ev.sig && ex.TextHash == built.TextHash
		var old map[string]model.EmbedChunk
		if hasEx && ex.State == "ok" && ex.Sig == ev.sig {
			if old, err = c.st.SemanticChunkVectors(ctx, it.Kind, it.Ref); err != nil {
				return committed, err
			}
		}
		for i, ch := range built.Chunks {
			if oc, ok := old[ch.Hash]; ok && oc.Dims == dims && len(oc.Vec) == dims {
				w.vecs[i] = Vec{Seq: ch.Seq, Scale: oc.Scale, Q: UnpackInt8(oc.Vec)}
				continue
			}
			if v, ok := c.carry[ev.sig+"|"+ch.Hash]; ok {
				w.vecs[i] = Vec{Seq: ch.Seq, Scale: v.Scale, Q: v.Q}
				continue
			}
			w.missing++
			if _, seen := texts[ch.Hash]; !seen {
				texts[ch.Hash] = ch.Text
				order = append(order, ch.Hash)
			}
			jobs[ch.Hash] = append(jobs[ch.Hash], jobRef{w, i})
		}
		works = append(works, w)
		if w.missing == 0 {
			if err := c.finishWork(ctx, gen, ev, w); err != nil {
				return committed, err
			}
			committed++
		}
	}
	if len(order) == 0 {
		return committed, nil
	}

	bs := ev.cfg.BatchSize
	if bs < 1 {
		bs = 1
	}
	consecBad := 0
	for off := 0; off < len(order); off += bs {
		end := off + bs
		if end > len(order) {
			end = len(order)
		}
		hashes := order[off:end]
		batch := make([]string, len(hashes))
		for i, h := range hashes {
			batch[i] = texts[h]
		}
		if c.chunkCount.Load()+int64(len(batch)) > int64(c.o.MaxChunks) {
			return committed, errFull
		}
		// 每个批次外发之前再看一眼代数：范围一变（取消勾选 / 取消类型 / 清除 / 重建），后面的批次一个都不再发出去
		// （已经在路上的那一个请求收回不了，它的结果会因为代数不符被丢弃，不会落库）。
		if c.currentGen() != gen {
			return committed, errScopeChanged
		}
		vecs, bad, err := c.embedTexts(ctx, ev, gen, batch, &consecBad)
		if err != nil {
			return committed, err
		}
		for i, h := range hashes {
			if bad[i] {
				for _, jr := range jobs[h] {
					jr.w.failed = true
				}
				continue
			}
			q, scale, qerr := Quantize(vecs[i])
			if qerr != nil || len(q) != dims {
				c.noteFailure("服务返回了不可用的向量")
				for _, jr := range jobs[h] {
					jr.w.failed = true
				}
				continue
			}
			c.remember(ev.sig+"|"+h, Vec{Scale: scale, Q: q})
			for _, jr := range jobs[h] {
				jr.w.vecs[jr.idx] = Vec{Seq: jr.w.built.Chunks[jr.idx].Seq, Scale: scale, Q: q}
				jr.w.missing--
			}
		}
		// 已经凑齐（或已确认无法嵌入）的条目立刻落库：进度不丢，内存及时释放
		for _, w := range works {
			if w.done || (!w.failed && w.missing > 0) {
				continue
			}
			if err := c.finishWork(ctx, gen, ev, w); err != nil {
				return committed, err
			}
			committed++
		}
		bo.reset()
		if !c.sleep(ctx, c.o.BatchPause) {
			return committed, ctx.Err()
		}
	}
	return committed, nil
}

// finishWork 把一个凑齐向量（或确认无法嵌入）的条目落库并同步内存索引。
func (c *Controller) finishWork(ctx context.Context, gen uint64, ev *eval, w *work) error {
	w.done = true
	oldChunks := 0
	if w.hasEx {
		oldChunks = w.existing.Chunks
	}
	entry := entryOf(w.it, w.built, ev.sig)
	if w.failed && w.capOnly {
		// 重做只是为了补上后半部分，而服务拒绝了新增的某一块（比如内容安全拦截）：原来已经嵌好的前半部分仍然有效，
		// 不能因为后半部分嵌不进去就把整条扔掉。保留旧条目（向量、截断标记都不动），只记下「这个上限已经试过了」，
		// 免得每一轮对账都再试一次；之后文本变了、或上限再提高时会重新处理。
		e := w.existing
		e.FP, e.WorkflowID, e.ProjectID, e.ConversationID = w.it.Info.FP, w.it.Info.WorkflowID, w.it.Info.ProjectID, w.it.Info.ConversationID
		e.ChunkCap = entry.ChunkCap
		c.mu.Lock()
		c.rt.failedNow++
		c.mu.Unlock()
		return c.commitTouchOrScopeErr(ctx, gen, e)
	}
	if w.failed {
		// 服务拒绝了这条内容里的某一块（比如内容安全拦截）：记为「无法嵌入」，内容不变就不再重试；换了模型 / 维度会重试一次。
		entry.State, entry.Sig = "skipped", failedSigPrefix+ev.sig
		c.mu.Lock()
		c.rt.failedNow++
		c.mu.Unlock()
		return c.commitOrScopeErr(ctx, gen, entry, nil, nil, oldChunks)
	}
	chunks := make([]model.EmbedChunk, len(w.vecs))
	for i, v := range w.vecs {
		chunks[i] = model.EmbedChunk{Seq: v.Seq, Hash: w.built.Chunks[i].Hash, Dims: len(v.Q), Scale: v.Scale, Vec: PackInt8(v.Q)}
	}
	if err := c.commitOrScopeErr(ctx, gen, entry, chunks, w.vecs, oldChunks); err != nil {
		return err
	}
	// 已落库的块不必再暂存
	for _, ch := range w.built.Chunks {
		delete(c.carry, ev.sig+"|"+ch.Hash)
	}
	return nil
}

func (c *Controller) remember(key string, v Vec) {
	if len(c.carry) >= carryMax {
		c.carry = map[string]Vec{} // 简单粗暴的上限：满了就清，最多多花一点 token
	}
	c.carry[key] = v
}

func (c *Controller) noteFailure(msg string) {
	c.mu.Lock()
	c.rt.lastErr, c.rt.lastErrAt = msg, c.o.Now()
	c.mu.Unlock()
}

// embedTexts 外发一批文本（受限速约束）。批被服务以 400 拒绝时逐条重试，把被拒的那几条单独挑出来（bad 的下标）；
// 连续 maxConsecutiveBad 条都被拒绝（中间没有成功）视为系统性问题，原样返回错误（调用方会自动暂停）。
func (c *Controller) embedTexts(ctx context.Context, ev *eval, gen uint64, texts []string, consecBad *int) ([][]float32, map[int]bool, error) {
	vecs, err := c.callEmbed(ctx, ev, gen, texts)
	if err == nil {
		*consecBad = 0
		return vecs, nil, nil
	}
	var ce *embedding.CallError
	if !errors.As(err, &ce) || ce.Kind != embedding.KindBadRequest {
		return nil, nil, err
	}
	bad := map[int]bool{}
	out := make([][]float32, len(texts))
	reject := func(i int, err error, ce *embedding.CallError) error {
		bad[i] = true
		*consecBad++
		c.noteFailure(ce.Message)
		if *consecBad >= maxConsecutiveBad {
			return err
		}
		return nil
	}
	if len(texts) == 1 {
		if e := reject(0, err, ce); e != nil {
			return nil, nil, e
		}
		return out, bad, nil
	}
	for i, t := range texts {
		v, err := c.callEmbed(ctx, ev, gen, []string{t})
		if err == nil {
			out[i] = v[0]
			*consecBad = 0
			continue
		}
		var ce2 *embedding.CallError
		if errors.As(err, &ce2) && ce2.Kind == embedding.KindBadRequest {
			if e := reject(i, err, ce2); e != nil {
				return nil, nil, e
			}
			continue
		}
		return nil, nil, err
	}
	return out, bad, nil
}

// callEmbed 是流水线唯一的出站入口（V5）：先过限速，再经 embedding.Service.Embed（预留预算 → 外呼 → 结算）。
func (c *Controller) callEmbed(ctx context.Context, ev *eval, gen uint64, texts []string) ([][]float32, error) {
	if d := c.cLimiter.reserve(len(texts)); d > 0 {
		if !c.sleep(ctx, d) {
			return nil, ctx.Err()
		}
	}
	// V2：限速睡眠期间范围可能变了（取消勾选 / 取消类型 / 清除 / 重建）：睡醒之后、真正外发之前再核一次代数。
	if c.currentGen() != gen {
		return nil, errScopeChanged
	}
	res, err := c.emb.Embed(ctx, texts)
	if err != nil {
		return nil, err
	}
	// 调用期间用户改了模型 / 维度：这批向量属于别的签名，不能按旧签名落库
	cur, err := c.st.GetEmbeddingConfig(ctx)
	if err != nil {
		return nil, err
	}
	if SigOf(cur) != ev.sig {
		return nil, errConfigChanged
	}
	if len(res.Vectors) != len(texts) {
		return nil, &embedding.CallError{Kind: embedding.KindBadResponse, Message: "服务返回的向量数量与输入不一致"}
	}
	return res.Vectors, nil
}

// ---- 落库（与内存索引同步，受 scopeGen 保护）----

func (c *Controller) commitOrScopeErr(ctx context.Context, gen uint64, e model.EmbedEntry, chunks []model.EmbedChunk, vecs []Vec, oldChunks int) error {
	ok, err := c.commit(ctx, gen, e, chunks, vecs, oldChunks)
	if err != nil {
		return err
	}
	if !ok {
		return errScopeChanged
	}
	return nil
}

func (c *Controller) commitTouchOrScopeErr(ctx context.Context, gen uint64, e model.EmbedEntry) error {
	c.dataMu.Lock()
	defer c.dataMu.Unlock()
	if c.scopeGen != gen {
		return errScopeChanged
	}
	if err := c.st.SemanticTouchEntry(ctx, e); err != nil {
		return err
	}
	if c.ix != nil {
		c.ix.SetMeta(metaOf(e))
	}
	return nil
}

// commit 在 dataMu 下写库并同步索引；勾选范围在这期间被改过（scopeGen 变了）就什么都不写，返回 false。
// 这是「取消勾选后不会被复活」的保证：取消勾选与落库都在 dataMu 下，且取消勾选会让 scopeGen 前进。
func (c *Controller) commit(ctx context.Context, gen uint64, e model.EmbedEntry, chunks []model.EmbedChunk, vecs []Vec, oldChunks int) (bool, error) {
	c.dataMu.Lock()
	defer c.dataMu.Unlock()
	if c.scopeGen != gen {
		return false, nil
	}
	if err := c.st.SemanticPut(ctx, e, chunks); err != nil {
		return true, err
	}
	c.chunkCount.Add(int64(len(chunks) - oldChunks))
	if c.ix != nil {
		if e.State == "ok" && c.ix.Sig() == e.Sig {
			if err := c.ix.Apply(metaOf(e), vecs); err != nil {
				// 理论上不会发生（维度在上面核对过）；万一发生，丢掉索引让下次查询从库里重新加载
				c.logf("内存索引写入失败，已丢弃索引：%v", err)
				c.releaseIndexLocked()
			}
		} else {
			c.ix.Remove(Key{e.Kind, e.Ref})
		}
	}
	return true, nil
}

// applyRetag 更新「归属快照变了、文本没变」的条目（比如文档从一个已勾选项目移到另一个）。
func (c *Controller) applyRetag(ctx context.Context, gen uint64, pl *plan) error {
	c.dataMu.Lock()
	defer c.dataMu.Unlock()
	if c.scopeGen != gen {
		return errScopeChanged
	}
	for _, it := range pl.retag {
		e := pl.entries[it.Kind][it.Ref]
		e.WorkflowID, e.ProjectID, e.ConversationID = it.Info.WorkflowID, it.Info.ProjectID, it.Info.ConversationID
		if err := c.st.SemanticTouchEntry(ctx, e); err != nil {
			return err
		}
		if c.ix != nil {
			c.ix.SetMeta(metaOf(e))
		}
	}
	return nil
}
