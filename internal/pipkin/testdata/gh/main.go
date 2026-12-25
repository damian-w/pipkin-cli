// Subprocess fixture for firmware release lookups. Never contacts GitHub.
package main

import (
	"fmt"
	"os"
	"strings"
)

func main() {
	call := os.Getenv("GH_PROMPT_DISABLED") + "|" + strings.Join(os.Args[1:], "|") + "\n"
	log, err := os.OpenFile(os.Getenv("PIPKIN_TEST_GH_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	fmt.Fprint(log, call)
	log.Close()
	switch os.Getenv("PIPKIN_TEST_GH_MODE") {
	case "signed-out":
		os.Exit(4)
	case "failed":
		os.Exit(1)
	}
	fmt.Print(os.Getenv("PIPKIN_TEST_GH_RESPONSE"))
	if os.Getenv("PIPKIN_TEST_GH_MODE") == "oversized" {
		// Valid JSON even if the caller mistakenly accepts a truncated response.
		fmt.Print(strings.Repeat(" ", 1<<20))
	}
}
