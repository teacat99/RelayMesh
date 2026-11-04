package semantic

import (
	"errors"
	"math"
)

// 向量存储格式：先 L2 归一化，再按向量内最大绝对值做对称 int8 量化（scale = max / 127）。
// 两个这样的向量的余弦相似度 ≈ Σ qa·qb · sa·sb。

// ErrBadVector 表示服务返回的向量不能用（空、含 NaN / Inf、全零）。
var ErrBadVector = errors.New("向量不可用（空、含非数字或全零）")

// Quantize 把一个浮点向量变成「int8 + scale」。输入不会被修改。
func Quantize(v []float32) (q []int8, scale float32, err error) {
	if len(v) == 0 {
		return nil, 0, ErrBadVector
	}
	var sum float64
	for _, x := range v {
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, 0, ErrBadVector
		}
		sum += f * f
	}
	if sum == 0 {
		return nil, 0, ErrBadVector
	}
	norm := math.Sqrt(sum)
	var maxAbs float64
	for _, x := range v {
		if a := math.Abs(float64(x)) / norm; a > maxAbs {
			maxAbs = a
		}
	}
	step := maxAbs / 127
	q = make([]int8, len(v))
	for i, x := range v {
		n := math.Round(float64(x) / norm / step)
		if n > 127 {
			n = 127
		} else if n < -127 {
			n = -127
		}
		q[i] = int8(n)
	}
	return q, float32(step), nil
}

// Dequantize 把量化向量还原成（近似的单位）浮点向量，测试与诊断用。
func Dequantize(q []int8, scale float32) []float32 {
	out := make([]float32, len(q))
	for i, x := range q {
		out[i] = float32(x) * scale
	}
	return out
}

// Dot 是两个 int8 向量的点积（长度必须相同，调用方保证）。int32 够用：127·127·维度 < 2^31，维度 ≤ 4096。
func Dot(a, b []int8) int32 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var s0, s1, s2, s3 int32
	i := 0
	for ; i+4 <= n; i += 4 {
		s0 += int32(a[i]) * int32(b[i])
		s1 += int32(a[i+1]) * int32(b[i+1])
		s2 += int32(a[i+2]) * int32(b[i+2])
		s3 += int32(a[i+3]) * int32(b[i+3])
	}
	for ; i < n; i++ {
		s0 += int32(a[i]) * int32(b[i])
	}
	return s0 + s1 + s2 + s3
}

// Score 由点积与两个 scale 还原出余弦相似度的近似值。
func Score(dot int32, sa, sb float32) float32 { return float32(dot) * sa * sb }

// PackInt8 / UnpackInt8 在 []int8 与数据库里存的 []byte 之间转换（同一份内存的两种看法，这里直接拷贝，简单可靠）。
func PackInt8(q []int8) []byte {
	b := make([]byte, len(q))
	for i, x := range q {
		b[i] = byte(x)
	}
	return b
}

func UnpackInt8(b []byte) []int8 {
	q := make([]int8, len(b))
	for i, x := range b {
		q[i] = int8(x)
	}
	return q
}
