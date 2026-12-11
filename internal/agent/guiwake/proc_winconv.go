package guiwake

import "time"

// Windows 的 FILETIME 是「自 1601-01-01 起的 100 纳秒数」，拆成高低各 32 位。这两个换算是纯函数，不带构建标签：
// Windows 读取器（proc_windows.go）用它们，夹具测试在所有平台上都能跑。

// windowsEpochToUnix 是 1601-01-01 到 1970-01-01 之间的 100 纳秒数。
const windowsEpochToUnix = 116444736000000000

// filetimeDuration 把 GetProcessTimes 给的「内核态 / 用户态时间」（本身就是时长，单位 100 纳秒）换成 time.Duration。
func filetimeDuration(high, low uint32) time.Duration {
	return time.Duration(int64(high)<<32|int64(low)) * 100
}

// filetimeTime 把 GetProcessTimes 给的「创建时间」（自 1601 年起的绝对时刻）换成 time.Time；读不到（0）返回零值。
func filetimeTime(high, low uint32) time.Time {
	v := int64(high)<<32 | int64(low)
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(0, (v-windowsEpochToUnix)*100)
}
