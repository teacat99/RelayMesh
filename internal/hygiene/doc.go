// Package hygiene 放仓库层面的体检测试（没有任何运行时代码）。
//
// 目前有四项：
//   - 所有 Go 源文件必须是 gofmt 干净的（见 gofmt_test.go）；
//   - Dockerfile.multistage 的多架构约定：重活固定在构建机原生平台、服务端按目标架构交叉编译（见 dockerfile_test.go，#211）；
//   - 镜像发布工作流的 latest 只有一个出处，即正式版标签那一轮：不随分支推送触发、显式规则只在正式版标签启用
//     （见 workflows_test.go，#434；v2.3.0 / v2.3.1 的 latest 都被 main 那一轮顶成过 dev 版本）；
//   - 公开文档（README、更新日志、docs/、四个公开工作流）不带内部任务号 / 决策号 / 确认项号，也不指向私有库独有的脚本与记录路径
//     （见 publicdocs_test.go，#434；v2.1.0、v2.2.0 发布后的残留扫描各翻出过一批，所以改在 `go test` 里拦）。
//
// 之所以做成测试而不是只靠约定，是因为 `go test ./...` 本来就是每次提交前都会跑的闸门，
// 放在这里不需要额外的 CI，也不会被「忘了跑 gofmt」之类的事绕过。
package hygiene
