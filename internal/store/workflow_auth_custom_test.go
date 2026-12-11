package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

func TestNormalizeAuthCustom(t *testing.T) {
	cases := []struct {
		name, rules, level string
		wantRules          string
		wantLevel          string
	}{
		{"空串是恢复默认，等级被忽略", "", "L0", "", ""},
		{"全空白也是恢复默认", " \n\t　", "bogus", "", ""},
		{"等级缺省按 L1", "读与分析直接做", "", "读与分析直接做", "L1"},
		{"等级大小写与空白不敏感", "写入先问", " l0 ", "写入先问", "L0"},
		{"换行与制表符折成单个空格", "读与分析直接做\r\n部署先问\n\n\t推送先问", "L1", "读与分析直接做 部署先问 推送先问", "L1"},
		{"多个空格与全角空格折成一个", "a   b　　c", "L1", "a b c", "L1"},
		{"去掉控制字符", "a\x00b\x07c", "L1", "abc", "L1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rules, level, err := NormalizeAuthCustom(tc.rules, tc.level)
			if err != nil || rules != tc.wantRules || level != tc.wantLevel {
				t.Fatalf("NormalizeAuthCustom(%q, %q) = %q, %q, %v；期望 %q, %q", tc.rules, tc.level, rules, level, err, tc.wantRules, tc.wantLevel)
			}
		})
	}

	// 上限与档位的规则摘要同一个口径（按字符计），而且是折叠空白之后再数。
	max := model.AuthProfileRulesMax
	if _, _, err := NormalizeAuthCustom(strings.Repeat("字", max), "L1"); err != nil {
		t.Fatalf("恰好 %d 个字应当合法：%v", max, err)
	}
	_, _, err := NormalizeAuthCustom(strings.Repeat("字", max+1), "L1")
	wantKind(t, err, ErrInvalidInput, "超长")
	if !strings.Contains(err.Error(), "241") {
		t.Fatalf("报错应带现在的字数：%v", err)
	}
	if _, _, err := NormalizeAuthCustom(strings.Repeat("字", max)+"\n\n\n  \n", "L1"); err != nil {
		t.Fatalf("尾部的空白不该算字数：%v", err)
	}
	if _, _, err := NormalizeAuthCustom(strings.Repeat("字 ", max/2), "L1"); err != nil {
		t.Fatalf("折叠后恰好 %d 字应当合法：%v", max-1, err)
	}

	// 等级只有 L0 / L1；规则为空时等级不校验（清除不应因为等级写错而失败）。
	for _, bad := range []string{"L2", "L3", "高", "L"} {
		_, _, err := NormalizeAuthCustom("规则", bad)
		wantKind(t, err, ErrInvalidInput, "等级 "+bad)
	}
}

func TestSaveAuthCustom_BumpsRevisionOnlyOnChange(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	// 从没自定义过：恢复默认什么也不做，也不建行。
	row, changed, err := st.SaveAuthCustom(ctx, "wf-a", "  ", "L1", "me", now)
	if err != nil || changed || row.AuthRev != 0 {
		t.Fatalf("从没自定义过再恢复默认应无操作：%+v changed=%v err=%v", row, changed, err)
	}
	var n int64
	if err := st.db.Model(&model.WorkflowPrompt{}).Where("workflow_id = ?", "wf-a").Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("不该建出提示词行：n=%d err=%v", n, err)
	}

	row, changed, err = st.SaveAuthCustom(ctx, "wf-a", "只读分析，写入先问", "l0", "alice", now)
	if err != nil || !changed || row.AuthRev != 1 || row.AuthRules != "只读分析，写入先问" || row.AuthLevel != "L0" || row.UpdatedBy != "alice" {
		t.Fatalf("首次保存：%+v changed=%v err=%v", row, changed, err)
	}
	// 同样的规则与等级（整理之后一样）再保存：不涨版本。
	row, changed, err = st.SaveAuthCustom(ctx, "wf-a", " 只读分析，写入先问\n", "L0", "alice", now.Add(time.Minute))
	if err != nil || changed || row.AuthRev != 1 {
		t.Fatalf("内容没变不该涨版本：%+v changed=%v err=%v", row, changed, err)
	}
	// 只改等级也算一个版本。
	row, changed, _ = st.SaveAuthCustom(ctx, "wf-a", "只读分析，写入先问", "L1", "bob", now.Add(2*time.Minute))
	if !changed || row.AuthRev != 2 || row.AuthLevel != "L1" || row.UpdatedBy != "bob" {
		t.Fatalf("只改等级应涨到 2：%+v", row)
	}
	// 恢复默认也算一个版本，等级清空。
	row, changed, _ = st.SaveAuthCustom(ctx, "wf-a", "", "L0", "bob", now.Add(3*time.Minute))
	if !changed || row.AuthRev != 3 || row.AuthRules != "" || row.AuthLevel != "" {
		t.Fatalf("恢复默认应涨到 3 且清空：%+v", row)
	}
	// 已经是默认再恢复默认：无操作。
	if _, changed, _ := st.SaveAuthCustom(ctx, "wf-a", "", "", "bob", now.Add(4*time.Minute)); changed {
		t.Fatalf("已是默认再恢复默认不该涨版本")
	}

	revs, err := st.ListPromptRevisions(ctx, "wf-a", model.PromptFieldAuth)
	if err != nil || len(revs) != 3 || revs[0].Rev != 3 || revs[0].Text != "" || revs[0].Level != "" ||
		revs[1].Rev != 2 || revs[1].Level != "L1" || revs[2].Rev != 1 || revs[2].Level != "L0" || revs[2].Actor != "alice" {
		t.Fatalf("历史版本应新的在前并带等级：%+v %v", revs, err)
	}
	// 缺少 workflow_id 被拒绝。
	_, _, err = st.SaveAuthCustom(ctx, " ", "规则", "L1", "me", now)
	wantKind(t, err, ErrInvalidInput, "空 workflow_id")
}

func TestSaveAuthCustom_IsIndependentOfResidentAndWake(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	if _, _, err := st.SaveResidentPrompt(ctx, "wf-i", "常驻一", "u", now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SaveResidentPrompt(ctx, "wf-i", "常驻二", "u", now); err != nil {
		t.Fatal(err)
	}
	row, changed, err := st.SaveAuthCustom(ctx, "wf-i", "自定义授权", "L1", "u", now)
	if err != nil || !changed {
		t.Fatalf("保存授权：%v %v", changed, err)
	}
	if row.ResidentRev != 2 || row.Resident != "常驻二" || row.AuthRev != 1 {
		t.Fatalf("保存授权不应动常驻版本：%+v", row)
	}
	// 反过来：保存常驻不动授权。
	row, _, _ = st.SaveResidentPrompt(ctx, "wf-i", "常驻三", "u", now)
	if row.AuthRev != 1 || row.AuthRules != "自定义授权" || row.AuthLevel != "L1" || row.ResidentRev != 3 {
		t.Fatalf("保存常驻不应动授权：%+v", row)
	}
	// 历史按字段分开：授权的历史里没有常驻的版本，反之亦然。
	auth, _ := st.ListPromptRevisions(ctx, "wf-i", model.PromptFieldAuth)
	res, _ := st.ListPromptRevisions(ctx, "wf-i", model.PromptFieldResident)
	if len(auth) != 1 || len(res) != 3 {
		t.Fatalf("历史应按字段分开：auth=%d resident=%d", len(auth), len(res))
	}
	// 常驻版本的 Level 恒为空。
	for _, r := range res {
		if r.Level != "" {
			t.Fatalf("常驻的历史版本不该带等级：%+v", r)
		}
	}
}

func TestSaveAuthCustom_TooLongIsRejectedWithoutSideEffects(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	if _, _, err := st.SaveAuthCustom(ctx, "wf-x", "原来的规则", "L1", "u", now); err != nil {
		t.Fatal(err)
	}
	_, _, err := st.SaveAuthCustom(ctx, "wf-x", strings.Repeat("长", model.AuthProfileRulesMax+1), "L1", "u", now)
	wantKind(t, err, ErrInvalidInput, "超长")
	_, _, err = st.SaveAuthCustom(ctx, "wf-x", "新规则", "L9", "u", now)
	wantKind(t, err, ErrInvalidInput, "错误等级")

	row, _ := st.GetWorkflowPrompt(ctx, "wf-x")
	if row.AuthRules != "原来的规则" || row.AuthRev != 1 {
		t.Fatalf("被拒绝的保存不该留下副作用：%+v", row)
	}
	if revs, _ := st.ListPromptRevisions(ctx, "wf-x", model.PromptFieldAuth); len(revs) != 1 {
		t.Fatalf("被拒绝的保存不该写历史：%+v", revs)
	}
}

func TestSaveAuthCustom_RevisionsKeepOnlyTheLatestTen(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	for i := 1; i <= 3; i++ {
		if _, _, err := st.SaveResidentPrompt(ctx, "wf-k", strings.Repeat("常", i), "u", now); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 12; i++ {
		if _, changed, err := st.SaveAuthCustom(ctx, "wf-k", strings.Repeat("规", i), "L1", "u", now.Add(time.Duration(i)*time.Minute)); err != nil || !changed {
			t.Fatalf("第 %d 次保存：%v %v", i, changed, err)
		}
	}
	revs, err := st.ListPromptRevisions(ctx, "wf-k", model.PromptFieldAuth)
	if err != nil || len(revs) != model.PromptRevisionKeep || revs[0].Rev != 12 || revs[len(revs)-1].Rev != 3 {
		t.Fatalf("授权应只留最近 %d 个版本（12 → 3）：%+v %v", model.PromptRevisionKeep, revs, err)
	}
	// ListPromptRevisions 本来就只读最近 10 条：要直接数库里的行，才能证明滚动删除真的做了（而不是读的时候截掉）。
	countRows := func(wf, field string) int64 {
		t.Helper()
		var n int64
		if err := st.db.Model(&model.WorkflowPromptRevision{}).Where("workflow_id = ? AND field = ?", wf, field).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := countRows("wf-k", model.PromptFieldAuth); n != int64(model.PromptRevisionKeep) {
		t.Fatalf("库里授权的历史应只剩 %d 行（滚动删除），实际 %d", model.PromptRevisionKeep, n)
	}
	// 别的字段的历史不受授权滚动删除的影响。
	if res, _ := st.ListPromptRevisions(ctx, "wf-k", model.PromptFieldResident); len(res) != 3 || countRows("wf-k", model.PromptFieldResident) != 3 {
		t.Fatalf("常驻的历史不该被授权的滚动删除波及：%d", len(res))
	}
	// 别的会话的历史也不受影响。
	if _, _, err := st.SaveAuthCustom(ctx, "wf-other", "别的会话", "L1", "u", now); err != nil {
		t.Fatal(err)
	}
	if revs, _ := st.ListPromptRevisions(ctx, "wf-other", model.PromptFieldAuth); len(revs) != 1 || countRows("wf-other", model.PromptFieldAuth) != 1 {
		t.Fatalf("别的会话应有自己的历史：%+v", revs)
	}
}

func TestRestoreAuthRevision(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	st.SaveAuthCustom(ctx, "wf-r", "第一版", "L0", "a", now)
	st.SaveAuthCustom(ctx, "wf-r", "第二版", "L1", "a", now.Add(time.Minute))
	st.SaveAuthCustom(ctx, "wf-r", "", "", "a", now.Add(2*time.Minute)) // 恢复默认：第 3 版（空）
	revs, _ := st.ListPromptRevisions(ctx, "wf-r", model.PromptFieldAuth)
	if len(revs) != 3 {
		t.Fatalf("应有 3 个版本：%+v", revs)
	}
	first, empty := revs[2], revs[0]

	// 回滚到第一版：规则与等级都回来，版本号继续往前走，历史不被改写。
	row, changed, err := st.RestoreAuthRevision(ctx, "wf-r", first.ID, "bob", now.Add(3*time.Minute))
	if err != nil || !changed || row.AuthRules != "第一版" || row.AuthLevel != "L0" || row.AuthRev != 4 || row.UpdatedBy != "bob" {
		t.Fatalf("回滚到第一版：%+v changed=%v err=%v", row, changed, err)
	}
	revs, _ = st.ListPromptRevisions(ctx, "wf-r", model.PromptFieldAuth)
	if len(revs) != 4 || revs[0].Rev != 4 || revs[0].Text != "第一版" || revs[0].Level != "L0" || revs[3].Text != "第一版" {
		t.Fatalf("回滚应追加一个新版本：%+v", revs)
	}
	// 回滚到当前内容：无操作。
	if _, changed, _ := st.RestoreAuthRevision(ctx, "wf-r", first.ID, "bob", now.Add(4*time.Minute)); changed {
		t.Fatalf("回滚到与现状一致的版本不该涨版本")
	}
	// 回滚到「恢复默认」那一版：清掉自定义。
	row, changed, err = st.RestoreAuthRevision(ctx, "wf-r", empty.ID, "bob", now.Add(5*time.Minute))
	if err != nil || !changed || row.AuthRules != "" || row.AuthLevel != "" || row.AuthRev != 5 {
		t.Fatalf("回滚到空版本应恢复默认：%+v changed=%v err=%v", row, changed, err)
	}

	// 不存在、别的字段、别的会话的版本都找不到。
	_, _, err = st.RestoreAuthRevision(ctx, "wf-r", 999999, "bob", now)
	wantKind(t, err, ErrNotFound, "不存在的版本")
	st.SaveResidentPrompt(ctx, "wf-r", "常驻", "a", now)
	resRevs, _ := st.ListPromptRevisions(ctx, "wf-r", model.PromptFieldResident)
	_, _, err = st.RestoreAuthRevision(ctx, "wf-r", resRevs[0].ID, "bob", now)
	wantKind(t, err, ErrNotFound, "常驻的版本不能当授权回滚")
	_, _, err = st.RestoreAuthRevision(ctx, "wf-someone-else", first.ID, "bob", now)
	wantKind(t, err, ErrNotFound, "别的会话的版本")
	// 反方向：授权的版本也不能拿去回滚常驻。
	_, _, err = st.RestoreResidentRevision(ctx, "wf-r", first.ID, "bob", now)
	wantKind(t, err, ErrNotFound, "授权的版本不能当常驻回滚")
}

func TestResolveWorkflowAuth(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	def, _ := st.DefaultAuthProfile(ctx)
	careful, err := st.CreateAuthProfile(ctx, AuthProfileInput{Name: strPtr("谨慎"), Level: strPtr("L0"), Rules: strPtr("写入先问")})
	if err != nil {
		t.Fatal(err)
	}

	// 没有自定义：Effective 就是 Base，与升级之前逐字一致。
	res, err := st.ResolveWorkflowAuth(ctx, "wf-n", 0)
	if err != nil || res.Custom || res.Rev != 0 || res.Base == nil || res.Base.ID != def.ID || res.Effective != res.Base {
		t.Fatalf("没有自定义应原样用档位：%+v %v", res, err)
	}
	res, _ = st.ResolveWorkflowAuth(ctx, "wf-n", careful.ID)
	if res.Base.ID != careful.ID || res.Effective.Name != "谨慎" || res.Effective.Level != "L0" || res.Effective.Rules != "写入先问" {
		t.Fatalf("选了谨慎档：%+v", res)
	}

	// 有自定义：名称接后缀，等级与规则取自定义，ID 仍是所选档位；档位行本身不被改写。
	st.SaveAuthCustom(ctx, "wf-n", "只做文档", "l0", "u", now)
	res, err = st.ResolveWorkflowAuth(ctx, "wf-n", careful.ID)
	if err != nil || !res.Custom || res.Rev != 1 || res.Base.ID != careful.ID || res.Effective.ID != careful.ID ||
		res.Effective.Name != "谨慎"+AuthCustomNameSuffix || res.Effective.Level != "L0" || res.Effective.Rules != "只做文档" {
		t.Fatalf("自定义覆盖：%+v %v", res, err)
	}
	if res.Base.Name != "谨慎" || res.Base.Rules != "写入先问" || res.Base.Level != "L0" {
		t.Fatalf("覆盖不该改写档位本身：%+v", res.Base)
	}
	if again, _ := st.GetAuthProfile(ctx, careful.ID); again.Rules != "写入先问" || again.Name != "谨慎" {
		t.Fatalf("库里的档位被改了：%+v", again)
	}
	// 换所选档位：自定义依旧压过它，只有 Base 跟着换。
	res, _ = st.ResolveWorkflowAuth(ctx, "wf-n", 0)
	if res.Base.ID != def.ID || res.Effective.Rules != "只做文档" || res.Effective.Name != def.Name+AuthCustomNameSuffix {
		t.Fatalf("换档位后自定义仍应生效：%+v", res)
	}
	// 所选档位被删：Base 回落到默认，自定义不受影响。
	res, _ = st.ResolveWorkflowAuth(ctx, "wf-n", 424242)
	if res.Base.ID != def.ID || !res.Custom {
		t.Fatalf("档位不存在应回落默认且保留自定义：%+v", res)
	}
	// 其他会话不受影响。
	if other, _ := st.ResolveWorkflowAuth(ctx, "wf-other", 0); other.Custom || other.Effective != other.Base {
		t.Fatalf("别的会话不该看到自定义：%+v", other)
	}
	// 行里等级为空（不应出现）按 L1 处理，不会产生空等级的 auth: 行。
	if err := st.db.Model(&model.WorkflowPrompt{}).Where("workflow_id = ?", "wf-n").Update("auth_level", "").Error; err != nil {
		t.Fatal(err)
	}
	if res, _ = st.ResolveWorkflowAuth(ctx, "wf-n", 0); res.Effective.Level != model.AuthLevelL1 {
		t.Fatalf("空等级应按 L1：%+v", res.Effective)
	}
}

func TestWorkflowModeInfo_CustomAuthDrivesProfileAndSignature(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	def, _ := st.DefaultAuthProfile(ctx)

	// 没开启过异步：即便存了自定义，也不解析档位（热路径零成本），也不影响同步回执。
	st.SaveAuthCustom(ctx, "wf-plain", "自定义", "L1", "u", now)
	st.RecordHookSeen("wf-plain", now)
	info, err := st.WorkflowModeInfo(ctx, "wf-plain", now)
	if err != nil || info.State.Ever || info.Profile != nil || info.AuthBase != nil || info.AuthCustom || info.Signature() != "" {
		t.Fatalf("从未开启异步的工作流不该解析授权：%+v %v", info, err)
	}

	st.RecordHookSeen("wf-a", now)
	if _, err := st.UpdateWorkflowMode(ctx, "wf-a", ModePatch{Enabled: boolPtr(true)}, now); err != nil {
		t.Fatal(err)
	}
	info, _ = st.WorkflowModeInfo(ctx, "wf-a", now)
	// INV：没自定义时，签名与升级之前逐字一致（直接用档位算），否则升级后所有回执会多出一次「授权已更新」。
	want := asyncmode.Signature(info.State, def.ID, asyncmode.Profile{Name: def.Name, Level: def.Level, Rules: def.Rules})
	if info.AuthCustom || info.Profile == nil || info.Profile.Name != def.Name || info.Signature() != want {
		t.Fatalf("没自定义时应与升级前一致：custom=%v profile=%+v sig=%q want=%q", info.AuthCustom, info.Profile, info.Signature(), want)
	}
	baseSig := info.Signature()

	// 自定义：Profile 被覆盖、AuthBase 仍是档位、签名变了（智能体会被补一次说明）。
	st.SaveAuthCustom(ctx, "wf-a", "只做文档与分析", "L0", "u", now)
	info, _ = st.WorkflowModeInfo(ctx, "wf-a", now)
	if !info.AuthCustom || info.AuthBase == nil || info.AuthBase.ID != def.ID || info.Profile.Rules != "只做文档与分析" ||
		info.Profile.Level != "L0" || info.Profile.Name != def.Name+AuthCustomNameSuffix {
		t.Fatalf("自定义应覆盖生效档位：%+v base=%+v", info.Profile, info.AuthBase)
	}
	customSig := info.Signature()
	if customSig == baseSig || customSig == "" {
		t.Fatalf("自定义应改变签名：%q vs %q", customSig, baseSig)
	}
	// 回执里的文字：auth: 行用自定义的规则与等级。
	line := asyncmode.AuthLine(asyncmode.Profile{Name: info.Profile.Name, Level: info.Profile.Level, Rules: info.Profile.Rules})
	if line != "auth: "+def.Name+AuthCustomNameSuffix+" [L0] 只做文档与分析" {
		t.Fatalf("auth: 行不对：%q", line)
	}
	// 只改规则内容也会改签名；改回原文，签名也回到原来的（同样内容同样签名）。
	st.SaveAuthCustom(ctx, "wf-a", "只做文档", "L0", "u", now)
	info, _ = st.WorkflowModeInfo(ctx, "wf-a", now)
	if info.Signature() == customSig {
		t.Fatalf("规则内容变了，签名应变")
	}
	st.SaveAuthCustom(ctx, "wf-a", "只做文档与分析", "L0", "u", now)
	info, _ = st.WorkflowModeInfo(ctx, "wf-a", now)
	if info.Signature() != customSig {
		t.Fatalf("同样的内容应得到同样的签名")
	}
	// 恢复默认：签名回到没自定义时的值——智能体会被告知「回到档位」。
	st.SaveAuthCustom(ctx, "wf-a", "", "", "u", now)
	info, _ = st.WorkflowModeInfo(ctx, "wf-a", now)
	if info.AuthCustom || info.Signature() != baseSig {
		t.Fatalf("恢复默认后签名应回到档位的：%q vs %q", info.Signature(), baseSig)
	}
}
