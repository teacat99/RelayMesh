package sdkshimver

import "fmt"

// MaxKeyBytes 是一把 Cursor API Key 的长度上限（字节）。垫片读文件 / 环境变量 / 兑换回来的 Key，
// 与 Hub 保存 Key，都按这个上限与下面的形状检查：Hub 肯存的，垫片一定肯收。
const MaxKeyBytes = 4096

// CheckKeyShape 排除明显不是一把 Key 的内容（过长、含空白或控制字符）。只看形状，不判断 Key 有没有效；
// 返回的错误文字不含 Key 本身，也不含前缀（可以直接拼进给用户看的提示）。
func CheckKeyShape(k string) error {
	if len(k) > MaxKeyBytes {
		return fmt.Errorf("太长了（超过 %d 字节），不像一把 Key", MaxKeyBytes)
	}
	for _, r := range k {
		if r <= ' ' || r == 0x7f {
			return fmt.Errorf("里有空白或控制字符：应该只有 Key 本身（不要带 KEY= 前缀、引号或多行）")
		}
	}
	return nil
}
