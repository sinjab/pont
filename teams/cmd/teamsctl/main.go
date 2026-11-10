// teamsctl — Microsoft Teams personal chats CLI for pont (work
// lane). Full command parity with the unofficial teams-cli fork
// (integration branch e08b507) on raw Go: no Node, no Playwright, no
// CGO — the token harvest rides raw CDP on a real Chrome.
package main

import (
	"os"

	"github.com/sinjab/pont/teams/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}
