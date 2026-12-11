package mobile

// 与 Android 外壳（Kotlin，android/app）共用的契约样例。两种语言各自的测试读同一批文件，任何一边偏离都会让自己的测试失败：
//
//	testdata/status_*.json         库 → 外壳：Status 的 JSON。本测试保证样例就是库真实的输出（UPDATE_GOLDEN=1 重新生成），
//	                               Kotlin 的 AgentStatusTest 用同一批文件保证解析器吃得下（含 \u003c 这类 Go 才会写的转义）。
//	testdata/config_kotlin_*.json  外壳 → 库：Kotlin 的 AgentSettingsTest 保证它生成的配置与样例一致，
//	                               本测试保证库接受它们（严格解码：未知键会被拒绝）并翻成预期的命令行与环境。

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

const demoMachine = "RM-3F9A-C21B-7D40-E8A6"

var statusGoldenCases = []struct {
	name string
	st   Status
}{
	{"stopped_never", Status{State: StateStopped}},
	{"starting", Status{State: StateStarting, Machine: demoMachine, Since: 1700000000000}},
	{"connecting", Status{State: string(agent.StateConnecting), Machine: demoMachine, Since: 1700000001000}},
	{"pending", Status{State: string(agent.StatePending), Machine: demoMachine, Since: 1700000002000}},
	{"online", Status{State: string(agent.StateOnline), Machine: demoMachine, Since: 1700000003000}},
	{"retrying", Status{State: string(agent.StateRetrying), Detail: "dial tcp 10.0.2.2:18793: connect: connection refused", RetryMs: 8000, Machine: demoMachine, Since: 1700000004000}},
	// Go 会把 < > & 写成 \u003c \u003e \u0026；引号 / 反斜杠 / 中文 / emoji 也都出现：Kotlin 的解析器必须全部还原
	{"retrying_escapes", Status{State: string(agent.StateRetrying), Detail: "服务端关闭连接 <code=1008> & \"quote\" \\ 😀", Code: 1008, RetryMs: 15000, Machine: demoMachine, Since: 1700000005000}},
	{"stopping", Status{State: StateStopping, Machine: demoMachine, Since: 1700000006000}},
	{"stopped_exit", Status{State: StateStopped, Detail: "Agent 退出，退出码 2：--pin \"sha256:ab\" 无效", Exit: "Agent 退出，退出码 2：--pin \"sha256:ab\" 无效", Machine: demoMachine, Since: 1700000007000}},
}

func readGolden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("读取样例 %s: %v（UPDATE_GOLDEN=1 go test ./internal/agent/mobile -run TestStatusJSONGolden 可重新生成状态样例）", name, err)
	}
	// Windows 上 git 默认把检出的文本文件换成 CRLF；样例的内容是 LF 的 JSON 行，比较前统一成 LF。
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

func TestStatusJSONGolden(t *testing.T) {
	update := os.Getenv("UPDATE_GOLDEN") == "1"
	for _, c := range statusGoldenCases {
		t.Run(c.name, func(t *testing.T) {
			// 与外壳实际拿到的是同一条路径：Runner.StatusJSON（json.Marshal(Status)）
			r := NewRunner("", "")
			r.st = c.st
			var buf bytes.Buffer
			buf.WriteString(r.StatusJSON())
			buf.WriteByte('\n')
			file := "status_" + c.name + ".json"
			if update {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join("testdata", file), buf.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			if got, want := buf.String(), readGolden(t, file); got != want {
				t.Fatalf("库的状态 JSON 与样例 %s 不一致：\n  库：  %q\n  样例：%q\n（改了 Status 的字段就要同时更新样例与 Kotlin 的解析，UPDATE_GOLDEN=1 重新生成）", file, got, want)
			}
		})
	}
}

// 样例文件的集合与上面的用例一一对应：多出来的文件会被 Kotlin 测试遍历到，却没有 Go 侧保证它是真实输出。
func TestStatusGoldenFilesAreExactlyTheCases(t *testing.T) {
	want := map[string]bool{}
	for _, c := range statusGoldenCases {
		want["status_"+c.name+".json"] = true
	}
	files, err := filepath.Glob(filepath.Join("testdata", "status_*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		base := filepath.Base(f)
		if !want[base] {
			t.Errorf("样例 %s 没有对应的用例：删掉它，或把它加进 statusGoldenCases", base)
		}
		delete(want, base)
	}
	for missing := range want {
		t.Errorf("缺少样例 %s（UPDATE_GOLDEN=1 go test ./internal/agent/mobile -run TestStatusJSONGolden 生成）", missing)
	}
}

// 用库真实的启动路径（StartJSON 同一套严格解码）读 Kotlin 生成的配置样例。
func decodeConfigStrict(t *testing.T, raw string) Config {
	t.Helper()
	var cfg Config
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		t.Fatalf("库不接受这份配置: %v\n%s", err, raw)
	}
	return cfg
}

func TestKotlinConfigGoldenIsAcceptedByTheLibrary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("样例里是 Android 的 POSIX 绝对路径，Windows 的 filepath.IsAbs 不认；这个库只在 Android 上用")
	}
	const pin1 = "sha256:3f9ac21b7d40e8a63f9ac21b7d40e8a63f9ac21b7d40e8a63f9ac21b7d40e8a6"
	const pin2 = "sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	const data = "/data/user/0/io.relaymesh.agent/files/agent"
	const home = data + "/home"
	const tmp = "/data/user/0/io.relaymesh.agent/cache/tmp"
	const deviceLog = "/data/user/0/io.relaymesh.agent/files/logs/device.log" // App 的设备日志（Hub 读取设备日志的来源之一，#427）

	cases := []struct {
		file     string
		wantArgs []string
		wantEnv  [][2]string
		check    func(t *testing.T, c Config)
	}{
		{
			file: "config_kotlin_minimal.json",
			wantArgs: []string{"run", "--server", "https://relay.example.com", "--data-dir", data, "--holder", "embedded",
				"--max-sessions", "4"},
			wantEnv: [][2]string{{"HOME", home}, {"TMPDIR", tmp}, {agent.EnvAndroidName, "Pixel 7"}, {agent.EnvAndroidInfo, "Android 14 (API 34)"}, {agent.EnvProvider, "native"},
				{agent.EnvDeviceLog, deviceLog}, {agent.EnvAgentLog, data + "/agent.log"}},
			check: func(t *testing.T, c Config) {
				if c.LogFile != data+"/agent.log" {
					t.Errorf("log_file = %q", c.LogFile)
				}
				if c.DeviceLogFile != deviceLog {
					t.Errorf("device_log_file = %q", c.DeviceLogFile)
				}
			},
		},
		{
			file: "config_kotlin_full.json",
			wantArgs: []string{"run", "--server", "http://10.0.2.2:18793", "--data-dir", data, "--holder", "embedded",
				"--pin", pin1, "--pin", pin2, "--insecure", "--deny-model-exec", "--no-record", "--no-ssh-gateway", "--max-sessions", "2"},
			wantEnv: [][2]string{{"HOME", home}, {"TMPDIR", tmp}, {agent.EnvAndroidName, "小明的 \"Pixel\" 😀"}, {agent.EnvAndroidInfo, "Android 14 (API 34)"}, {agent.EnvProvider, "native"},
				{agent.EnvDeviceLog, deviceLog}, {agent.EnvAgentLog, data + "/agent.log"}},
			check: func(t *testing.T, c Config) {
				if !c.DenyModelExec || !c.NoRecord || !c.NoSSHGateway || !c.Insecure {
					t.Errorf("本机开关没有全部生效: %+v", c)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			cfg := decodeConfigStrict(t, readGolden(t, tc.file))
			norm, err := cfg.normalize()
			if err != nil {
				t.Fatalf("normalize: %v", err)
			}
			if got := norm.args(); !reflect.DeepEqual(got, tc.wantArgs) {
				t.Errorf("命令行不符:\n  got  %q\n  want %q", got, tc.wantArgs)
			}
			if got := norm.env(); !reflect.DeepEqual(got, tc.wantEnv) {
				t.Errorf("环境变量不符:\n  got  %q\n  want %q", got, tc.wantEnv)
			}
			tc.check(t, norm)
		})
	}
}
