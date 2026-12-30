//go:build js

package main

import "syscall/js"

// main gives the page physisLab(request): JSON in, JSON out, or an Error.
func main() {
	l := &lab{}
	js.Global().Set("physisLab", js.FuncOf(func(_ js.Value, args []js.Value) any {
		a, err := l.serve(args[0].String())
		if err != nil {
			return js.Global().Get("Error").New(err.Error())
		}
		return a
	}))
	js.Global().Call("dispatchEvent", js.Global().Get("Event").New("physis-lab-ready"))
	select {}
}
