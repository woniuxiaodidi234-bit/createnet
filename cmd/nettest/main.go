// Command nettest is the full program: hub, probe and measurement tools.
package main

import (
	"os"
	_ "time/tzdata" // peak hours need time zones on every platform

	"github.com/woniuxiaodidi234-bit/nettest/internal/cli"
)

func main() {
	cmds := cli.MeasureCommands()
	cmds["hub"] = hubCommand(webFS())
	cmds["probe"] = cli.Group("nettest probe", "探针：run 运行、install 安装为服务、uninstall 卸载", cli.ProbeCommands(cli.FullProbeBin))
	cmds["forward"] = cli.ForwardCommand("nettest", cli.FullProbeBin)
	cmds["line"] = cli.LineCommand("nettest", cli.FullProbeBin)
	cli.Main("nettest", os.Args[1:], cmds)
}
