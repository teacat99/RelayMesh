package hygiene

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dockerStage 是多阶段 Dockerfile 里的一个构建阶段。
type dockerStage struct {
	from string   // 该阶段的 FROM 指令（整行）
	ins  []string // 阶段内其余指令：续行已合并成一行，注释与空行已去掉
}

// parseDockerStages 按 `FROM ... AS <名字>` 把 Dockerfile 切成阶段（键是阶段名）。
// 只做这几个测试需要的最小解析：去注释、合并反斜杠续行、识别 FROM。
func parseDockerStages(t *testing.T, path string) map[string]*dockerStage {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("读不到 %s（%v），跳过", path, err)
	}
	stages := map[string]*dockerStage{}
	var cur *dockerStage
	add := func(ins string) {
		ins = strings.TrimSpace(ins)
		if ins == "" {
			return
		}
		fields := strings.Fields(ins)
		if strings.EqualFold(fields[0], "FROM") {
			cur = &dockerStage{from: ins}
			for i := 1; i+1 < len(fields); i++ {
				if strings.EqualFold(fields[i], "AS") {
					stages[fields[i+1]] = cur
				}
			}
			return
		}
		if cur != nil {
			cur.ins = append(cur.ins, ins)
		}
	}
	pending := ""
	for _, line := range strings.Split(string(raw), "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "#") {
			continue // 注释（续行中间的注释行也不算指令的一部分）
		}
		if strings.HasSuffix(trim, "\\") {
			pending += strings.TrimSuffix(trim, "\\") + " "
			continue
		}
		add(pending + trim)
		pending = ""
	}
	add(pending)
	return stages
}

func multistageStages(t *testing.T) map[string]*dockerStage {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skipf("找不到仓库根目录的 go.mod（%s），跳过: %v", root, err)
	}
	stages := parseDockerStages(t, filepath.Join(root, "Dockerfile.multistage"))
	for _, name := range []string{"frontend-builder", "backend-builder", "agent-builder", "runner"} {
		if stages[name] == nil {
			t.Fatalf("Dockerfile.multistage 里找不到阶段 %q（阶段改名了？请同步这个测试）", name)
		}
	}
	return stages
}

// TestMultistageBuildersRunOnBuildPlatform 保证多架构镜像里「重活」都在构建机原生平台上跑。
//
// 背景（#211）：前端构建、服务端编译、Agent 交叉编译如果也按目标架构跑，arm64 那一路就要在 QEMU 里
// 跑 npm ci / vite / go build，比原生慢得多（发 v2.0.0-rc.1 时，这一步在 GitHub Actions 上远远超过之前版本的
// 10～15 分钟）。只有最后的 runner 阶段（装证书、建用户）必须按目标架构，因为它决定镜像的 CPU 架构。
func TestMultistageBuildersRunOnBuildPlatform(t *testing.T) {
	stages := multistageStages(t)
	for _, name := range []string{"frontend-builder", "backend-builder", "agent-builder"} {
		if from := stages[name].from; !strings.Contains(from, "--platform=$BUILDPLATFORM") {
			t.Errorf("阶段 %s 必须固定在构建机原生平台（FROM --platform=$BUILDPLATFORM …），否则多架构构建会在 QEMU 里跑它: %s", name, from)
		}
	}
	if from := stages["runner"].from; strings.Contains(from, "--platform") {
		t.Errorf("runner 阶段必须按目标架构（不要写 --platform），它决定镜像的 CPU 架构: %s", from)
	}
}

// TestMultistageServerBinaryCrossCompilesToTarget 保证服务端二进制是按「目标架构」交叉编译的。
//
// 服务端阶段改成跑在构建机原生平台之后，如果 go build 没有带上 GOARCH，arm64 镜像里装进去的就是 amd64 的二进制：
// 构建照样成功，镜像照样推送，只有在 arm64 机器上启动时才会报「exec format error」——这是最难发现的一类错误，所以单独守住。
func TestMultistageServerBinaryCrossCompilesToTarget(t *testing.T) {
	st := multistageStages(t)["backend-builder"]

	declared := map[string]bool{}
	build := ""
	for _, in := range st.ins {
		fields := strings.Fields(in)
		if len(fields) >= 2 && strings.EqualFold(fields[0], "ARG") {
			declared[strings.SplitN(fields[1], "=", 2)[0]] = true
		}
		if len(fields) >= 2 && strings.EqualFold(fields[0], "ENV") && (strings.Contains(in, "GOOS") || strings.Contains(in, "GOARCH")) {
			t.Errorf("backend-builder 不能用 ENV 固定 GOOS / GOARCH（算指纹的 go run 要在构建机原生平台上跑）: %s", in)
		}
		if strings.Contains(in, "go build") && strings.Contains(in, "./cmd/relaymesh") && !strings.Contains(in, "./cmd/relaymesh-") {
			build = in
		}
	}
	for _, arg := range []string{"TARGETOS", "TARGETARCH"} {
		if !declared[arg] {
			t.Errorf("backend-builder 需要声明 ARG %s，BuildKit 才会把目标平台传进这个阶段", arg)
		}
	}
	if build == "" {
		t.Fatal("backend-builder 里找不到编译服务端的 go build 指令")
	}
	if !strings.Contains(build, `GOOS="${TARGETOS`) {
		t.Errorf("服务端的 go build 要带 GOOS=\"${TARGETOS…}\": %s", build)
	}
	if !strings.Contains(build, `GOARCH="${TARGETARCH`) {
		t.Errorf("服务端的 go build 要带 GOARCH=\"${TARGETARCH…}\"，否则 arm64 镜像里会装进 amd64 的二进制: %s", build)
	}
	// 算指纹的 go run 在构建机原生平台上跑：GOOS / GOARCH 只能出现在它之后（只作用于后面的 go build）
	run := strings.Index(build, "go run ./cmd/agentrev")
	if run < 0 {
		t.Fatalf("服务端的编译指令里找不到算指纹的 go run ./cmd/agentrev: %s", build)
	}
	if i := strings.Index(build, "GOARCH="); i >= 0 && i < run {
		t.Errorf("GOARCH 不能出现在 go run ./cmd/agentrev 之前，否则算指纹的程序会被编成目标架构、在构建机上跑不起来: %s", build)
	}
}

// TestMultistageSDKShimIsOptInAndNeverWindows 守住「垫片不进公开发行物」这条边界（#384 二期，用户批准的范围）。
//
// 垫片（cmd/relaymesh-sdk-agent，Cursor SDK 启动器）放进镜像的 agent-dist，由 Hub 的 /sdk/cursor/ 分发。
// 但它不随公开发行物分发：公开仓库的 CI、publish-docker.sh、release-gate.sh 构建出来的镜像必须与以前完全一样。
// 所以 Dockerfile.multistage 里它由构建参数 WITH_SDK_SHIM 控制、默认关闭，只有私有部署脚本 deploy-direct.sh 显式打开；
// 垫片没有 Windows 版，Windows 那一路也不能构建它（否则整个镜像构建会在 Windows 目标上失败）。
func TestMultistageSDKShimIsOptInAndNeverWindows(t *testing.T) {
	st := multistageStages(t)["agent-builder"]

	shimRuns := 0
	for _, in := range st.ins {
		fields := strings.Fields(in)
		if len(fields) >= 2 && strings.EqualFold(fields[0], "ARG") && strings.HasPrefix(fields[1], "WITH_SDK_SHIM") && fields[1] != "WITH_SDK_SHIM=0" {
			t.Errorf("WITH_SDK_SHIM 的默认值必须是 0（公开构建不带垫片）: %s", in)
		}
		if !strings.Contains(in, "./cmd/relaymesh-sdk-agent") {
			continue
		}
		shimRuns++
		build := strings.Index(in, "./cmd/relaymesh-sdk-agent")
		guard := strings.Index(in, `[ "${WITH_SDK_SHIM}" = "1" ]`)
		if guard < 0 || guard > build {
			t.Errorf("编译垫片必须放在 [ \"${WITH_SDK_SHIM}\" = \"1\" ] 之下（默认不构建）: %s", in)
		}
		// 守卫条件与垫片的 go build 在同一个 if 里，且排除 Windows。
		ifBlock := in[guard:build]
		if !strings.Contains(ifBlock, `[ "${os}" != "windows" ]`) {
			t.Errorf("垫片没有 Windows 版，编译前必须排除 Windows: %s", ifBlock)
		}
		if !strings.Contains(ifBlock, "go build") {
			t.Errorf("垫片的 go build 应紧跟守卫: %s", ifBlock)
		}
		if strings.Contains(ifBlock, "; fi") {
			t.Errorf("守卫与垫片的 go build 之间不能已经结束了 if（守卫没有罩住编译）: %s", ifBlock)
		}
		if !strings.Contains(in, `-o "/out/relaymesh-sdk-agent-${os}-${arch}"`) {
			t.Errorf("垫片产物的名字必须是 /out/relaymesh-sdk-agent-${os}-${arch}（无扩展名，与 internal/installer 的白名单一致）: %s", in)
		}
		if strings.Contains(in, "relaymesh-sdk-agent-${os}-${arch}${ext}") {
			t.Errorf("垫片没有 .exe 变体: %s", in)
		}
	}
	if shimRuns != 1 {
		t.Errorf("agent-builder 里应恰有一条指令编译垫片，实际 %d 条", shimRuns)
	}
	// 别的阶段不能偷偷构建 / 拷贝垫片。
	for name, other := range multistageStages(t) {
		if name == "agent-builder" {
			continue
		}
		for _, in := range other.ins {
			if strings.Contains(in, "relaymesh-sdk-agent") {
				t.Errorf("阶段 %s 不该提到垫片（它只在 agent-builder 里按参数构建，随 /out 整体拷贝）: %s", name, in)
			}
		}
	}
}

// TestSDKShimStaysOutOfPublicBuildPaths 保证公开构建路径上没有任何东西打开 WITH_SDK_SHIM，也没有别的 Dockerfile 带垫片；
// 只有私有部署脚本显式传 1。
func TestSDKShimStaysOutOfPublicBuildPaths(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	read := func(rel string) (string, bool) {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return "", false
		}
		return string(b), true
	}
	if _, ok := read("go.mod"); !ok {
		t.Skip("找不到仓库根目录，跳过")
	}
	// 公开构建路径：这些文件里都不能出现 WITH_SDK_SHIM 或垫片。
	for _, rel := range []string{
		"Dockerfile", "Dockerfile.agent",
		".github/workflows/docker-publish.yml", ".github/workflows/docker-publish-agent.yml",
		".github/workflows/release-binaries.yml", ".github/workflows/ci.yml", ".github/workflows/sync-public-release.yml",
		"scripts/publish-docker.sh", "scripts/release-gate.sh",
	} {
		body, ok := read(rel)
		if !ok {
			continue
		}
		for _, banned := range []string{"WITH_SDK_SHIM", "relaymesh-sdk-agent"} {
			if strings.Contains(body, banned) {
				t.Errorf("%s 不该出现 %q：垫片不随公开发行物分发，公开构建路径必须保持原样", rel, banned)
			}
		}
	}
	// 私有部署脚本显式打开，且只接受 0 / 1（拼错不能悄悄变成「没带垫片」）。
	deploy, ok := read("scripts/deploy-direct.sh")
	if !ok {
		t.Skip("没有 scripts/deploy-direct.sh（公开仓库不含 scripts/），跳过")
	}
	if !strings.Contains(deploy, `--build-arg WITH_SDK_SHIM="${WITH_SDK_SHIM}"`) {
		t.Error("deploy-direct.sh 应把 WITH_SDK_SHIM 传给 docker build")
	}
	if !strings.Contains(deploy, `WITH_SDK_SHIM="${RELAYMESH_WITH_SDK_SHIM:-1}"`) {
		t.Error("deploy-direct.sh 默认应带垫片（RELAYMESH_WITH_SDK_SHIM 默认 1）")
	}
	if !strings.Contains(deploy, "0|1)") {
		t.Error("deploy-direct.sh 应校验 RELAYMESH_WITH_SDK_SHIM 只能是 0 或 1")
	}
}
