// Command nettest-probe is the lightweight probe-only program.
package main

import (
	"os"

	"github.com/woniuxiaodidi234-bit/nettest/internal/cli"
)

func main() {
	cmds := cli.MeasureCommands()
	for k, v := range cli.ProbeCommands(cli.LiteProbeBin) {
		cmds[k] = v
	}
	cmds["forward"] = cli.ForwardCommand("nettest-probe", cli.LiteProbeBin)
	cmds["line"] = cli.LineCommand("nettest-probe", cli.LiteProbeBin)
	cli.Main("nettest-probe", os.Args[1:], cmds)
}
