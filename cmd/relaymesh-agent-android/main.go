//go:build android && cgo

// relaymesh-agent-android 把 Agent 编成 Android 的 c-shared 库（librelaymesh_agent.so），由 App 的 Kotlin 前台服务经 JNI 在进程内加载（#355，评估 §10）。
//
// 为什么是进程内而不是子进程：Android 12+ 的「幻影进程」清理把 App 的全部后代进程算进全机共享的 32 个上限，
// 超出就先杀最老的——Agent 作为子进程自己就是最老的那个（S0 实测第一个被杀的就是它）；进程内形态不受影响。
//
// 这里只做 JNI ↔ internal/agent/mobile 的字符串翻译，没有任何业务逻辑（业务与测试在 mobile 包里，Linux 上可测）。
// Java 侧的声明见 android/app/src/main/kotlin/io/relaymesh/agent/AgentNative.kt，类名与方法名必须与下面的导出名一致。
//
// 字符串走 UTF-16（GetStringChars / NewString），不走 GetStringUTFChars / NewStringUTF：
// 后者是「修改版 UTF-8」，遇到 emoji（设备名、日志里都可能有）会被 CheckJNI 判为非法而中止进程。
package main

/*
#include <jni.h>
#include <stdlib.h>

static jsize rm_len(JNIEnv* env, jstring s) { return (*env)->GetStringLength(env, s); }
static const jchar* rm_chars(JNIEnv* env, jstring s) { return (*env)->GetStringChars(env, s, 0); }
static void rm_release(JNIEnv* env, jstring s, const jchar* c) { (*env)->ReleaseStringChars(env, s, c); }
static jstring rm_new(JNIEnv* env, const jchar* c, jsize n) { return (*env)->NewString(env, c, n); }
*/
import "C"

import (
	"unicode/utf16"
	"unsafe"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/mobile"
)

// version / rev 由构建通过 -ldflags "-X main.version=… -X main.rev=…" 注入（见 scripts/android/build-agent-lib.sh），与 cmd/relaymesh-agent 同一套。
var (
	version = "dev"
	rev     = ""
)

var runner *mobile.Runner

func init() {
	agent.Version = version
	agent.Rev = rev
	runner = mobile.NewRunner(version, rev)
}

// goString 把 Java 字符串转成 Go 字符串（经 UTF-16，emoji 正确）；null 当作空串。
func goString(env *C.JNIEnv, s C.jstring) string {
	if s == 0 { // cgo 把指向不完整类型的 jstring 映射成整数类型
		return ""
	}
	n := int(C.rm_len(env, s))
	if n == 0 {
		return ""
	}
	p := C.rm_chars(env, s)
	if p == nil {
		return ""
	}
	defer C.rm_release(env, s, p)
	return string(utf16.Decode(unsafe.Slice((*uint16)(unsafe.Pointer(p)), n)))
}

// javaString 把 Go 字符串转成 Java 字符串；内存不足时返回 null（Kotlin 侧的返回类型是 String?，按错误处理）。
func javaString(env *C.JNIEnv, s string) C.jstring {
	u := utf16.Encode([]rune(s))
	if len(u) == 0 {
		return C.rm_new(env, nil, 0)
	}
	return C.rm_new(env, (*C.jchar)(unsafe.Pointer(&u[0])), C.jsize(len(u)))
}

//export Java_io_relaymesh_agent_AgentNative_start
func Java_io_relaymesh_agent_AgentNative_start(env *C.JNIEnv, _ C.jclass, cfg C.jstring) C.jstring {
	return javaString(env, runner.StartJSON(goString(env, cfg)))
}

//export Java_io_relaymesh_agent_AgentNative_stop
func Java_io_relaymesh_agent_AgentNative_stop(env *C.JNIEnv, _ C.jclass, ms C.jint) C.jstring {
	return javaString(env, runner.StopMs(int(ms)))
}

//export Java_io_relaymesh_agent_AgentNative_status
func Java_io_relaymesh_agent_AgentNative_status(env *C.JNIEnv, _ C.jclass) C.jstring {
	return javaString(env, runner.StatusJSON())
}

//export Java_io_relaymesh_agent_AgentNative_logs
func Java_io_relaymesh_agent_AgentNative_logs(env *C.JNIEnv, _ C.jclass, n C.jint) C.jstring {
	return javaString(env, runner.LogsText(int(n)))
}

//export Java_io_relaymesh_agent_AgentNative_machineCode
func Java_io_relaymesh_agent_AgentNative_machineCode(env *C.JNIEnv, _ C.jclass, dataDir C.jstring) C.jstring {
	return javaString(env, mobile.MachineCode(goString(env, dataDir)))
}

//export Java_io_relaymesh_agent_AgentNative_resetIdentity
func Java_io_relaymesh_agent_AgentNative_resetIdentity(env *C.JNIEnv, _ C.jclass, dataDir C.jstring) C.jstring {
	return javaString(env, runner.ResetIdentity(goString(env, dataDir)))
}

//export Java_io_relaymesh_agent_AgentNative_version
func Java_io_relaymesh_agent_AgentNative_version(env *C.JNIEnv, _ C.jclass) C.jstring {
	return javaString(env, version+" "+rev)
}

// c-shared 库必须有 main，但不会被调用。
func main() {}
