//go:build !windows

package holder

import (
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 条件式排空遇上正在运行的模型命令（#337 M4）。命令是 Unix shell 写法（sleep / true），
// 所以和 exec_test.go 一样只在非 Windows 上跑；其余不依赖命令的排空用例仍在 drain_ctl_test.go 里全平台运行。

func TestExecDrainIfIdleRefusesWhileACommandRuns(t *testing.T) {
	m, sink := newTestExec(t, nil)
	id := testRunID(91)
	if f := m.StartRun(termproto.Run{ID: id, Cmd: "sleep 1; echo done"}); f != nil {
		t.Fatal(f)
	}
	if ok, n := m.DrainIfIdle(); ok || n != 1 {
		t.Fatalf("有命令在运行时不应排空: ok=%v n=%d", ok, n)
	}
	// 没排空，门是开着的：还能接受新命令。
	id2 := testRunID(92)
	if f := m.StartRun(termproto.Run{ID: id2, Cmd: "true"}); f != nil {
		t.Fatalf("没排空就应继续接受命令: %+v", f)
	}
	sink.waitEnd(t, id2)
	if end := sink.waitEnd(t, id); end.State != termproto.RunExited {
		t.Fatalf("命令不应受影响: %+v", end)
	}
	// 命令都结束了：空闲，可以排空；排空后拒绝新命令；撤销后又能接受。
	if ok, n := m.DrainIfIdle(); !ok || n != 0 {
		t.Fatalf("空闲时应能排空: ok=%v n=%d", ok, n)
	}
	if f := m.StartRun(termproto.Run{ID: testRunID(93), Cmd: "true"}); f == nil || f.Reason != termproto.RunFailDraining {
		t.Fatalf("排空后应拒绝新命令: %+v", f)
	}
	m.ClearDraining()
	id4 := testRunID(94)
	if f := m.StartRun(termproto.Run{ID: id4, Cmd: "true"}); f != nil {
		t.Fatalf("撤销排空后应能接受命令: %+v", f)
	}
	sink.waitEnd(t, id4)
}

// 有模型命令在跑：条件式排空被拒，守护进程不退出、命令跑完；命令结束之后再请求才接受，并随即退出。
func TestRunDrainIfIdleRespectsRunningModelCommands(t *testing.T) {
	dataDir := shortDataDir(t)
	opts, _ := fakeRunOptions(dataDir)
	socket, _, wait := startRun(t, opts)
	ctl := &peer{t: t, client: dialRole(t, socket, RoleController)}
	ctl.expect(termproto.TSessions)
	ctl.sendJSON(termproto.Run{T: termproto.TRun, ID: testRunID(95), Cmd: "sleep 1.5"})
	ctl.expect(termproto.TRunStarted)

	adm := dialRole(t, socket, RoleAdmin)
	reply, err := RequestDrainIfIdle(drainCtx(t), adm)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Accepted || reply.Reason != DrainBusy || reply.Runs != 1 {
		t.Fatalf("有模型命令在跑时应拒绝: %+v", reply)
	}
	exited := make(chan error, 1)
	go func() { exited <- wait() }()
	select {
	case <-exited:
		t.Fatal("没有排空，守护进程不应退出")
	case <-time.After(700 * time.Millisecond):
	}
	// 命令结束后（等它自然跑完），再请求就接受了。
	var again IPCDrainReply
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		adm2 := dialRole(t, socket, RoleAdmin)
		again, err = RequestDrainIfIdle(drainCtx(t), adm2)
		if err != nil {
			t.Fatal(err)
		}
		if again.Accepted {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !again.Accepted {
		t.Fatalf("命令结束后应能接受: %+v", again)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("应干净退出: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("接受排空之后守护进程应退出")
	}
}
