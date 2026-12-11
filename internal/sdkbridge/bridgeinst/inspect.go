package bridgeinst

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// 桥的来源（bridge status 里的 source）。查找顺序：--bridge-bin → RELAYMESH_SDK_BRIDGE_BIN → 垫片自己装的 current → PATH。
const (
	SourceFlag      = "flag"      // --bridge-bin
	SourceEnv       = "env"       // RELAYMESH_SDK_BRIDGE_BIN
	SourceInstalled = "installed" // <状态目录>/bridge/current/cursor-sdk-bridge（垫片安装的）
	SourcePath      = "path"      // PATH 里的 cursor-sdk-bridge
	SourceNone      = "none"
)

// ResolveBridge 按查找顺序确定要用的桥。flag / env 给了就用它（哪怕文件不在——让启动时报出确切原因，而不是悄悄换一个）。
// lookPath 注入以便测试（生产传 exec.LookPath）。没有桥返回 ("", SourceNone)。
func ResolveBridge(flagBin, envBin string, l Layout, lookPath func(string) (string, error)) (path, source string) {
	if v := strings.TrimSpace(flagBin); v != "" {
		return v, SourceFlag
	}
	if v := strings.TrimSpace(envBin); v != "" {
		return v, SourceEnv
	}
	if exe, _, ok := l.CurrentExe(); ok {
		return exe, SourceInstalled
	}
	if lookPath != nil {
		if p, err := lookPath(ExeName); err == nil && p != "" {
			return p, SourcePath
		}
	}
	return "", SourceNone
}

// InstalledInfo 是布局里一个已装版本的概况。
type InstalledInfo struct {
	Version     string `json:"version"`
	Current     bool   `json:"current"`
	Previous    bool   `json:"previous"`
	Size        int64  `json:"size,omitempty"`
	Source      string `json:"source,omitempty"`
	InstalledAt string `json:"installed_at,omitempty"`
}

// BridgeStatus 是 bridge status 里「桥」一栏。
type BridgeStatus struct {
	Found         bool            `json:"found"`
	Source        string          `json:"source"`
	Path          string          `json:"path,omitempty"`
	Version       string          `json:"version,omitempty"` // 垫片安装的才有：版本目录名
	Executable    bool            `json:"executable"`
	Size          int64           `json:"size,omitempty"`
	ExeSHA256     string          `json:"exe_sha256,omitempty"`
	Integrity     string          `json:"integrity"` // ok / mismatch / no_record / not_checked / not_installed（不是垫片安装的，没有记录可比）
	ManifestOK    bool            `json:"manifest_ok"`
	Current       string          `json:"current,omitempty"`
	CurrentState  string          `json:"current_state"` // ok / missing / broken
	Previous      string          `json:"previous,omitempty"`
	PreviousState string          `json:"previous_state"`
	Installed     []InstalledInfo `json:"installed"`
	Record        *Record         `json:"record,omitempty"`
}

// Inspect 报告桥的现状：不联网、不启动桥。verifyHash 为真时对垫片安装的桥算可执行文件的 SHA-256 并与 .rm-installed.json 比对
// （约 0.2～0.5 秒）；为假时只比大小。
func Inspect(l Layout, plat Platform, flagBin, envBin string, lookPath func(string) (string, error), verifyHash bool) BridgeStatus {
	st := BridgeStatus{Installed: []InstalledInfo{}, Integrity: "not_installed"}
	st.Current, st.CurrentState = l.linkState(linkCurrent)
	st.Previous, st.PreviousState = l.linkState(linkPrevious)
	for _, v := range l.versions() {
		info := InstalledInfo{Version: v, Current: v == st.Current, Previous: v == st.Previous}
		if fi, err := os.Stat(l.ExePath(v)); err == nil {
			info.Size = fi.Size()
		}
		if r, err := l.readRecord(v); err == nil {
			info.Source, info.InstalledAt = r.Source, r.InstalledAt
		}
		st.Installed = append(st.Installed, info)
	}

	path, source := ResolveBridge(flagBin, envBin, l, lookPath)
	st.Source, st.Path = source, path
	if source == SourceNone {
		return st
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return st
	}
	st.Found = true
	st.Size = fi.Size()
	st.Executable = fi.Mode().Perm()&0o111 != 0
	if source != SourceInstalled {
		return st
	}

	v := st.Current // SourceInstalled 就是 current 链接指向的那个
	st.Version = v
	rec, rerr := l.readRecord(v)
	if rerr != nil {
		st.Integrity = "no_record"
	} else {
		st.Record = &rec
		switch {
		case rec.ExeSize > 0 && rec.ExeSize != st.Size:
			st.Integrity = "mismatch"
		case !verifyHash:
			st.Integrity = "not_checked"
		default:
			sum, _, herr := hashFile(path)
			switch {
			case herr != nil:
				st.Integrity = "mismatch"
			case sum != rec.ExeSHA256:
				st.ExeSHA256, st.Integrity = sum, "mismatch"
			default:
				st.ExeSHA256, st.Integrity = sum, "ok"
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(l.VersionDir(v), manifestFileName)); err == nil && len(b) <= maxManifestBytes {
		var m Manifest
		if json.Unmarshal(b, &m) == nil && checkManifest(m, plat) == nil {
			st.ManifestOK = true
		}
	}
	return st
}

// Hazard 是一条隐患提示（只提示，不改桥、不改行为）。
type Hazard struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// guardProbePath 是桥的写保护要解析的父目录之一（macOS）；它对当前用户「权限不足」时，桥会把所有路径都当成不可写。
const guardProbePath = "/private/etc/ssl"

// Hazards 列出当前环境里已知会让桥出问题的隐患。statFn 注入以便测试（生产传 os.Stat）。
func Hazards(statFn func(string) (os.FileInfo, error)) []Hazard {
	var hs []Hazard
	if statFn == nil {
		statFn = os.Stat
	}
	if _, err := statFn(guardProbePath); err != nil && errors.Is(err, os.ErrPermission) {
		hs = append(hs, Hazard{
			Code: "write_guard_unresolved_parent",
			Message: "对 " + guardProbePath + " 没有访问权限（EACCES）：桥的写保护会把所有路径都当成不可写，" +
				"Write 工具会整个失效（shell 重定向仍然能写）。请让这个目录对当前用户可进入、可读。",
		})
	}
	return hs
}
