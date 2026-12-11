//go:build !linux && !darwin && !windows

package guiwake

import "context"

// systemProcSource 在没有读取器的平台上返回一个永远报「不支持」的来源。
func systemProcSource() ProcSource { return unsupportedProcs{} }

type unsupportedProcs struct{}

func (unsupportedProcs) List(context.Context) ([]RawProc, error) { return nil, ErrProcUnsupported }
