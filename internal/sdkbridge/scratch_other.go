//go:build !unix

package sdkbridge

// AcquireScratch 在没有 flock 的平台（Windows）上不做私有临时目录：返回空路径（调用方沿用系统的临时目录）。
// 令牌目录的残留留给系统临时目录的常规清理。
func AcquireScratch(dir string) (string, func(), error) {
	return "", func() {}, nil
}
