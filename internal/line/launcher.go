package line

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Launcher is a line.sh launcher (docs/04 section 3.1, docs/07 section 3):
// a script that makes sure the machine has a nettest-probe with the line
// command and then runs "nettest-probe line" with its own arguments. It
// gets the program from one of two places.
type Launcher struct {
	// Hub and Pin: the hub's /line.sh, which downloads from the hub's
	// /dl/ directory. Pin is the hub's key pin, or "" for a hub that a
	// system-trusted certificate or plain HTTP serves. The hub address
	// must be validated already (no quotes).
	Hub, Pin string
	// Repo, Tag and Sums: the line.sh of a GitHub release, which downloads
	// release Tag of Repo ("owner/name") and checks the file against Sums
	// (LauncherArchs → hex SHA-256 of nettest-probe-linux-<arch>).
	Repo, Tag string
	Sums      map[string]string
}

// LauncherArchs are the architectures the launcher installs, named as in
// the release files nettest-probe-linux-<arch>.
var LauncherArchs = []string{"amd64", "arm64", "arm", "386"}

var (
	repoRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}$`)
	tagRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	sumRe  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ReleaseURL is the line.sh of the newest release of repo.
func ReleaseURL(repo string) string {
	return "https://github.com/" + repo + "/releases/latest/download/line.sh"
}

// OneLiner is the command that runs the launcher at url with args. pin is
// the hub's key pin, or "" when the certificate needs no pin.
func OneLiner(url, pin, args string) string {
	if pin != "" {
		return "curl -fsSL -k --pinnedpubkey " + shQuote(pin) + " " + shQuote(url) + " | sudo sh -s -- " + args
	}
	return "curl -fsSL " + shQuote(url) + " | sudo sh -s -- " + args
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Script returns the launcher.
func (l Launcher) Script() (string, error) {
	switch {
	case l.Repo != "":
		if !repoRe.MatchString(l.Repo) || strings.Contains(l.Repo, "..") {
			return "", fmt.Errorf("仓库名 %q 应为 owner/name", l.Repo)
		}
		if !tagRe.MatchString(l.Tag) {
			return "", fmt.Errorf("版本标签 %q 无效", l.Tag)
		}
		var sums strings.Builder
		for _, a := range LauncherArchs {
			s := l.Sums[a]
			if !sumRe.MatchString(s) {
				return "", fmt.Errorf("缺少 nettest-probe-linux-%s 的 SHA-256", a)
			}
			fmt.Fprintf(&sums, "  %s) sum=%s ;;\n", a, s)
		}
		r := strings.NewReplacer("@REPO@", l.Repo, "@TAG@", l.Tag, "@SUMS@", sums.String())
		return r.Replace(releaseHead + launcherCommon + releaseTail), nil
	case l.Hub != "":
		if strings.ContainsAny(l.Hub+l.Pin, "'\"\\$`\n") {
			return "", errors.New("汇总端地址或指纹里有不允许的字符")
		}
		r := strings.NewReplacer("@HUB@", l.Hub, "@PIN@", l.Pin)
		return r.Replace(hubHead + launcherCommon + hubTail), nil
	}
	return "", errors.New("启动脚本需要汇总端地址或 GitHub 仓库")
}

const hubHead = `#!/bin/sh
# nettest 线路搭建（由汇总端生成，说明见 docs/07）：
# 确保这台机器上有支持 line 命令的 nettest-probe，然后运行 nettest-probe line 加上参数。
set -eu
HUB='@HUB@'
PIN='@PIN@'
`

const releaseHead = `#!/bin/sh
# nettest 线路搭建（GitHub 发布版 @TAG@，https://github.com/@REPO@ ，说明见 docs/07）：
# 下载这个版本的 nettest-probe 并核对 SHA-256，然后运行 nettest-probe line 加上参数。
set -eu
REPO='@REPO@'
TAG='@TAG@'
`

// launcherCommon checks the machine. Its architectures are LauncherArchs.
const launcherCommon = `
die() { printf '错误: %s\n' "$*" >&2; exit 1; }

[ "$(uname -s)" = Linux ] || die "线路只能搭在 Linux 服务器上"
[ "$(id -u)" = 0 ] || die "需要 root 权限，请用 sudo sh 运行"
[ $# -gt 0 ] || die "缺少参数：落地机用 landing，中转机用 relay 线路码，GOST 菜单用 gost"
m=$(uname -m)
case "$m" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  armv7*|armv8l|armhf) arch=arm ;;
  i386|i486|i586|i686|x86) arch=386 ;;
  *) die "不支持的处理器架构: $m" ;;
esac
file="nettest-probe-linux-$arch"
bin=/usr/local/bin/nettest-probe
tmp="$bin.new.$$"
`

const hubTail = `
if ! "$bin" line -h >/dev/null 2>&1; then
  mkdir -p /usr/local/bin
  trap 'rm -f "$tmp"' EXIT
  echo "下载 $file ..."
  if command -v curl >/dev/null 2>&1; then
    if [ -n "$PIN" ]; then
      curl -fsSL -k --pinnedpubkey "$PIN" -o "$tmp" "$HUB/dl/$file" || die "下载失败（汇总端的 dist 目录里有 $file 吗？）"
    else
      curl -fsSL -o "$tmp" "$HUB/dl/$file" || die "下载失败（汇总端的 dist 目录里有 $file 吗？）"
    fi
  elif [ -z "$PIN" ] && command -v wget >/dev/null 2>&1; then
    wget -qO "$tmp" "$HUB/dl/$file" || die "下载失败"
  else
    die "需要先安装 curl"
  fi
  chmod 755 "$tmp"
  "$tmp" line -h >/dev/null 2>&1 || die "下载的程序无法在这台机器上运行（架构不匹配？）"
  mv -f "$tmp" "$bin"
  echo "已安装 $bin"
fi
NETTEST_HUB="$HUB" NETTEST_PIN="$PIN" exec "$bin" line "$@" </dev/null
`

// releaseTail installs the release's program unless the machine already
// runs that version, so running a newer line.sh also upgrades it.
const releaseTail = `case "$arch" in
@SUMS@esac

if [ "$("$bin" version 2>/dev/null || true)" != "$TAG" ]; then
  url="https://github.com/$REPO/releases/download/$TAG/$file"
  mkdir -p /usr/local/bin
  trap 'rm -f "$tmp"' EXIT
  echo "下载 $url ..."
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 -o "$tmp" "$url" || die "下载失败。这台机器连不上 GitHub 时，改用汇总端网页「搭建线路」里的命令"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "$tmp" "$url" || die "下载失败。这台机器连不上 GitHub 时，改用汇总端网页「搭建线路」里的命令"
  else
    die "需要先安装 curl（Debian/Ubuntu: apt install -y curl）"
  fi
  command -v sha256sum >/dev/null 2>&1 || die "缺少 sha256sum，无法核对下载的程序"
  [ "$(sha256sum "$tmp" | cut -d ' ' -f 1)" = "$sum" ] || die "下载的程序和发布时的 SHA-256 不一致，已丢弃"
  chmod 755 "$tmp"
  "$tmp" line -h >/dev/null 2>&1 || die "下载的程序无法在这台机器上运行（架构不匹配？）"
  mv -f "$tmp" "$bin"
  echo "已安装 $bin（$TAG）"
fi
NETTEST_LINE_URL="https://github.com/$REPO/releases/latest/download/line.sh" exec "$bin" line "$@" </dev/null
`
