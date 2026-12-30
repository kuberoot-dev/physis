//go:build !js

package main

import (
	"bufio"
	"fmt"
	"os"
)

func main() {
	l := &lab{}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 1<<26)
	for in.Scan() {
		a, err := l.serve(in.Text())
		if err != nil {
			fmt.Fprintln(os.Stderr, "engine:", err)
			os.Exit(1)
		}
		fmt.Println(a)
	}
}
