// Command winsim is a simulated Claude Code for Windows, where the simulated
// CLIs of the other tests cannot run because they are shell scripts.
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println("2.1.358")
		return
	}
	step := os.Getenv("HARO_STEP")
	prompt, _ := io.ReadAll(os.Stdin)
	write := func(name, text string) {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			panic(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			panic(err)
		}
	}
	artifacts := filepath.Join(".haro", "artifacts")
	switch step {
	case "design":
		write(filepath.Join(artifacts, "design.md"), "A design\n")
	case "implement":
		write("feature.txt", "done\n")
	case "review":
		if _, err := os.Stat("feature.txt"); err != nil {
			panic(err)
		}
		write(filepath.Join(artifacts, "review.md"), "Reviewed\n")
	case "long":
		if _, err := os.Stat("half.txt"); err != nil { // the first attempt is cancelled
			write("half.txt", "half\n")
			time.Sleep(time.Minute)
		}
	case "silent":
		if _, err := os.Stat("silent.txt"); err != nil {
			write("silent.txt", "preserved\n")
			time.Sleep(time.Minute)
		}
	}
	write(filepath.Join(artifacts, "result.json"), fmt.Sprintf(`{"outcome":"pass","summary":"%d bytes read","findings":[]}`, len(prompt)))
	fmt.Println(`{"type":"system","subtype":"init","session_id":"c-1"}`)
	fmt.Println(`{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"c-1","total_cost_usd":0.5,"permission_denials":[]}`)
}
