package main

import (
	"fmt"
	"os"
	"strings"
)

// Messages go to the panel console. While QEMU runs, the terminal is in raw mode,
// so every line ends with \r\n (a bare \n would not return to the start of the line).

var lang = "ja"

func initLang() {
	if strings.HasPrefix(os.Getenv("AVM_LANG"), "en") {
		lang = "en"
	}
}

// t returns the message in the current language.
func t(ja, en string) string {
	if lang == "en" {
		return en
	}
	return ja
}

func line(color, s string) string {
	return "\033[1;" + color + "m[AshikaVM]\033[0m " + strings.ReplaceAll(s, "\n", "\r\n") + "\r\n"
}

func say(ja, en string, a ...any)  { fmt.Fprint(os.Stdout, line("36", fmt.Sprintf(t(ja, en), a...))) }
func warn(ja, en string, a ...any) { fmt.Fprint(os.Stderr, line("33", fmt.Sprintf(t(ja, en), a...))) }

func die(ja, en string, a ...any) {
	fmt.Fprint(os.Stderr, line("31", fmt.Sprintf(t(ja, en), a...)))
	os.Exit(1)
}
