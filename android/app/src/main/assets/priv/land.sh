# 落地特权宿主可执行文件（#372 阶段 2）：把随 APK 的 libagentexec.so 复制到 /data/local/tmp 下只有特权身份能进的私有目录，并校验摘要。
#
# 这份脚本以特权身份（root）经 `su -c` 运行，由 App 渲染后传入；App 与端到端脚本（scripts/android/e2e-priv.sh）读的是同一份文件。
# 占位符在渲染前都被逐个校验过（路径只含安全字符、摘要是 64 位小写十六进制），渲染一次完成、替换进去的内容不会再被扫描：
#   @BIN@  所有版本的可执行文件所在的目录      @DIR@  本版本的目录（@BIN@ 的子目录）
#   @SRC@  随 APK 解出来的源文件              @SHA@  源文件的 sha256
# 幂等：目标已存在且摘要一致就不再复制。完成后清掉 @BIN@ 下别的版本。只用 mksh + toybox 自带的命令。
set -e
umask 077
mkdir -p '@DIR@'
prune() {
  for d in '@BIN@'/*; do
    [ "$d" = '@DIR@' ] || rm -rf "$d"
  done
}
if [ -x '@DIR@/agentexec' ] && [ "$(sha256sum '@DIR@/agentexec' | cut -d' ' -f1)" = '@SHA@' ]; then
  prune
  echo 'landed:reuse'
  exit 0
fi
cp '@SRC@' '@DIR@/agentexec.new'
chmod 0700 '@DIR@/agentexec.new'
if [ "$(sha256sum '@DIR@/agentexec.new' | cut -d' ' -f1)" != '@SHA@' ]; then
  rm -f '@DIR@/agentexec.new'
  echo 'landed:digest-mismatch' >&2
  exit 3
fi
mv -f '@DIR@/agentexec.new' '@DIR@/agentexec'
prune
echo 'landed:copied'
