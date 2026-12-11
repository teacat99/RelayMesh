package agentstate

import (
	"testing"
	"time"
)

// 真实节奏的回放（#327，2026-11-06 对生产的只读观察）：
//
// 第一版折叠按「每 0.7 秒一对 Read」的短实验定参数（PollKeep 3 秒、PollQuiet 5 秒），上线后对生产做了三段共约 150 秒的
// AwaitShell 等待（每 100ms 取一次接口，记下每个新的 last_event_at）：轮询其实是一阵一阵的——阵内相邻事件 0.55～0.7 秒，
// 阵与阵之间会安静 2.5～5.04 秒。3 秒的维持窗口每段等待都会被阵间静默切断 2～6 次，切一次徽标就闪 2～3 秒。
// 这里把那三段的事件时间（相对每段第一个事件、毫秒）原样放进来回放：新参数一次也不闪，旧参数照样会闪（证明测试不是空转）。
//
// 事件的开始 / 结束无法从接口里区分，回放按「开始、结束、开始、结束……」交替排；采样粒度 100ms，同一 100ms 内的两个事件只留下较晚的一个。
var realPollTraces = []struct {
	name   string
	events []int
}{
	{"idle_45s", []int{0, 627, 785, 1413, 1576, 2132, 2293, 2959, 3225, 3769, 3909, 4468, 4585, 5170, 5301, 7908, 8605, 8801, 10468, 10593, 11129, 11285, 11970, 12523, 12711, 16617, 16767, 18477, 18660, 19284, 19502, 20124, 24332, 25092, 25252, 25849, 25998, 26666, 27211, 27359, 28212, 28767, 29060, 29618, 29746, 30326, 30440, 32027, 32148, 32686, 32823, 36126, 36255, 36834, 36999, 39147, 39276}},
	{"idle_60s", []int{0, 120, 1231, 1383, 1986, 2123, 2843, 2972, 3521, 3641, 4192, 4301, 4834, 4950, 5480, 6315, 6840, 6980, 7606, 7718, 8270, 8382, 8924, 9048, 9602, 9745, 10326, 10468, 11009, 11136, 11674, 11787, 12581, 12994, 13540, 13655, 14212, 14333, 15006, 15535, 15692, 16239, 16397, 17799, 18537, 19103, 19257, 19825, 19942, 20490, 20623, 21215, 21341, 21874, 22004, 22633, 22761, 23468, 24004, 24122, 24725, 24877, 27115, 27324, 28047, 29839, 30722, 30846, 31394, 31542, 32086, 35374, 35958, 36115, 36801, 37446, 37559, 38084, 38197, 39814, 39941, 40494, 40647, 42760, 44657, 46149, 46265, 47002, 47157, 49234, 50627, 50734, 51277, 51418, 56419}},
	{"output_every_10s_50s", []int{0, 138, 737, 886, 3438, 3560, 6082, 6308, 8436, 8560, 9260, 11347, 16387, 16945, 17082, 17636, 17776, 20153, 23976, 24774, 28323, 28475, 29047, 29199, 29760, 30999, 31687, 32265, 35587, 36188, 37929, 38473, 38596, 39243, 39373, 39978, 40123, 43898, 44026, 44712, 46883, 46999, 47545, 47675, 52266}},
}

// replayDisplay 把一段轮询事件灌进 Apply，从第一次展示成 wait_shell 起，每 100ms 取一次展示用的子状态，
// 返回认出等待的时刻（毫秒，-1 = 一直没认出）与之后展示子状态切换的次数（0 = 一次也没闪）。
// 只采样到最后一个事件为止：等待结束之后退回「思考」是应该的，不算闪。
func replayDisplay(cfg Config, th Thresholds, events []int) (foldedAtMs, switches int) {
	s, _ := Apply(Snapshot{}, ev(-2000, EvPrompt).event(), cfg)
	foldedAtMs = -1
	cur := ""
	sample := func(ms int) {
		sub := Evaluate(EvalInput{Snap: s, Now: at(ms)}, th).Sub
		if foldedAtMs < 0 {
			if sub == SubWaitShell {
				foldedAtMs, cur = ms, sub
			}
			return
		}
		if sub != cur {
			switches++
			cur = sub
		}
	}
	for i, ms := range events {
		name := EvToolStart
		if i%2 == 1 {
			name = EvToolEnd
		}
		s, _ = Apply(s, ev(ms, name).withTool("Read").event(), cfg)
		end := ms + 1
		if i+1 < len(events) {
			end = events[i+1]
		}
		for now := ms; now < end; now += 100 {
			sample(now)
		}
	}
	return foldedAtMs, switches
}

// 新参数：三段真实的等待里，认出之后徽标一次都不闪。
func TestRealPollTracesDoNotFlickerOnceFolded(t *testing.T) {
	cfg, th := DefaultConfig(), DefaultThresholds()
	for _, tr := range realPollTraces {
		t.Run(tr.name, func(t *testing.T) {
			foldedAt, switches := replayDisplay(cfg, th, tr.events)
			if foldedAt < 0 {
				t.Fatalf("整段等待都没有认出来")
			}
			if switches != 0 {
				t.Fatalf("认出（%dms）之后展示子状态切换了 %d 次", foldedAt, switches)
			}
			// 认出要在合理的时间内：最慢的一段（命令在输出内容、轮询稀疏、每 2.1～2.6 秒一对）也不该拖过 6 秒
			// （旧的 PollGap 2.5 秒卡在这个间隔上，那一段拖到 11 秒才认出来）。
			if foldedAt > 6_000 {
				t.Fatalf("认出得太晚：%dms", foldedAt)
			}
		})
	}
}

// 旧参数（PollGap 2.5 秒、PollKeep 3 秒、PollQuiet 5 秒）：同样的三段等待里会反复闪回，稀疏的那段还要拖到 11 秒才认出来——
// 证明上面那条回放不是空转，也钉住「为什么要把 PollGap 放宽到 3 秒、维持窗口放宽到 8 秒」。
func TestRealPollTracesFlickerWithTheOldTightWindow(t *testing.T) {
	cfg, th := DefaultConfig(), DefaultThresholds()
	cfg.PollGap = 2500 * time.Millisecond
	cfg.PollKeep = 3 * time.Second
	th.PollQuiet = 5 * time.Second
	total := 0
	for _, tr := range realPollTraces {
		foldedAt, switches := replayDisplay(cfg, th, tr.events)
		if foldedAt < 0 {
			t.Fatalf("%s：旧参数也该认得出等待", tr.name)
		}
		t.Logf("%s：旧参数认出于 %dms，之后切换 %d 次", tr.name, foldedAt, switches)
		total += switches
		if tr.name == "output_every_10s_50s" && foldedAt < 10_000 {
			t.Fatalf("%s：旧的 PollGap 2.5 秒该拖到 10 秒以后才认出来，实际 %dms，回放没有复现当时的识别延迟", tr.name, foldedAt)
		}
	}
	if total < 6 {
		t.Fatalf("旧参数在三段真实等待里只切换了 %d 次，回放没有复现当时的闪烁", total)
	}
}

// 三段回放里，阵间静默的最大值就是 pollMaxMeasuredGapMs：常量与数据一致（改了数据要同步改常量，反之亦然）。
func TestRealPollTracesMatchTheMeasuredMaxGap(t *testing.T) {
	maxGap := 0
	for _, tr := range realPollTraces {
		for i := 1; i < len(tr.events); i++ {
			if g := tr.events[i] - tr.events[i-1]; g > maxGap {
				maxGap = g
			}
		}
	}
	// 数据里最长的间隔是 output_every_10s_50s 里 11347 → 16387 的 5040ms（idle_60s 在命令结束前的最后一次读是 5001ms）。
	if maxGap != pollMaxMeasuredGapMs {
		t.Fatalf("回放数据里最长的间隔 %dms，与常量 pollMaxMeasuredGapMs=%d 不符", maxGap, pollMaxMeasuredGapMs)
	}
}
