package cli

import "testing"

// 设备日志读取只在 Android 且外壳给出了日志文件路径时才提供；别的情况一律不提供（握手里也不声明）。
func TestDeviceLogOptions(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	both := map[string]string{"RELAYMESH_DEVICE_LOG": " /d/device.log ", "RELAYMESH_AGENT_LOG": "/d/agent.log"}

	if o := deviceLogOptions("android", env(both), "/data"); o == nil || o.DataDir != "/data" || o.Device != "/d/device.log" || o.Agent != "/d/agent.log" {
		t.Fatalf("Android 且给了两个路径应提供（路径去首尾空白）: %+v", o)
	}
	if o := deviceLogOptions("android", env(map[string]string{"RELAYMESH_AGENT_LOG": "/d/agent.log"}), "/data"); o == nil || o.Device != "" || o.Agent != "/d/agent.log" {
		t.Fatalf("只给一个来源也可以: %+v", o)
	}
	if o := deviceLogOptions("android", env(map[string]string{}), "/data"); o != nil {
		t.Fatalf("没给路径不该提供: %+v", o)
	}
	if o := deviceLogOptions("android", env(both), ""); o != nil {
		t.Fatalf("没有数据目录（开关文件无处放）不该提供: %+v", o)
	}
	for _, goos := range []string{"linux", "windows", "darwin"} {
		if o := deviceLogOptions(goos, env(both), "/data"); o != nil {
			t.Fatalf("%s 即使设了环境变量也不提供: %+v", goos, o)
		}
	}
}
