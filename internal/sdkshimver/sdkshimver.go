// Package sdkshimver 放 SDK 垫片（relaymesh-sdk-agent）与 Hub 共用的几个小契约：垫片的版本号与版本比较，
// 以及一把 Key 的形状检查（keyshape.go）。
//
// 垫片自己的主包很大（桥的启动、目录接口、安装器……），而 Hub 只需要「垫片现在是哪个版本」这一个字符串
// 来提示「主机上的垫片有更新」，以及「这串东西像不像一把 Key」这一条规则——所以把它们单独放在一个只依赖标准库的叶子包里：
// 垫片与 Hub 各自引用，谁也不必把对方的大包拖进来（Agent 更不会依赖它，指纹不受影响）。
package sdkshimver

import (
	"regexp"
	"strconv"
)

// Version 是这个构建里垫片的版本，格式 `主.次.修订-p<阶段>`（历史：0.1.0-p1、0.2.0-p2、0.3.0-p2、0.4.0-p2〔#406：新增 agents 子命令与 agents-list-v1 能力〕、
// 0.4.1-p2〔#408：收到停止信号 15 秒后桥还没退就杀它的进程组（「死人开关」），没有新的命令行与能力串〕）。
// 垫片的行为或对外契约（命令行、状态 JSON、能力串）变了就改它；Hub 用它判断主机上的垫片是不是旧的。
const Version = "0.4.1-p2"

var versionRe = regexp.MustCompile(`^([0-9]{1,6})\.([0-9]{1,6})\.([0-9]{1,6})(?:-p([0-9]{1,6}))?$`)

// Compare 比较两个垫片版本：a 比 b 旧返回 -1，相同 0，新 1；任何一个不是认识的格式时 ok 为 false
// （调用方此时只能说「两者不同」，不能说谁新谁旧）。比较顺序是 主、次、修订、阶段；没有阶段后缀的写法按阶段 0 算。
func Compare(a, b string) (cmp int, ok bool) {
	pa, oka := parse(a)
	pb, okb := parse(b)
	if !oka || !okb {
		return 0, false
	}
	for i := range pa {
		switch {
		case pa[i] < pb[i]:
			return -1, true
		case pa[i] > pb[i]:
			return 1, true
		}
	}
	return 0, true
}

func parse(s string) ([4]int, bool) {
	var out [4]int
	m := versionRe.FindStringSubmatch(s)
	if m == nil {
		return out, false
	}
	for i := 1; i <= 4; i++ {
		if m[i] == "" {
			continue
		}
		n, err := strconv.Atoi(m[i])
		if err != nil {
			return out, false
		}
		out[i-1] = n
	}
	return out, true
}
