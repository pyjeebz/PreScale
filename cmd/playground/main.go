//go:build js && wasm

// Command playground is PreScale for a browser. It gives the page one function,
// prescaleRun(request, tell). Tell is called with "step" after each attempt, then once with
// "result" or "error", and a second argument in JSON. A new run stops the one before it,
// which then says nothing more.
package main

import (
	"context"
	"encoding/json"
	"syscall/js"

	"github.com/pyjeebz/prescale/internal/playground"
)

func main() {
	stop := func() {}
	last := make(chan struct{})
	close(last)
	js.Global().Set("prescaleRun", js.FuncOf(func(_ js.Value, args []js.Value) any {
		stop()
		ctx, cancel := context.WithCancel(context.Background())
		before, done := last, make(chan struct{})
		stop, last = cancel, done
		in, page := args[0].String(), args[1]
		go func() {
			defer close(done)
			<-before // two runs at once would disturb each other's timing
			run(ctx, in, page)
		}()
		return nil
	}))
	select {}
}

func run(ctx context.Context, in string, page js.Value) {
	tell := func(kind string, v any) {
		if ctx.Err() != nil {
			return
		}
		data, err := json.Marshal(v)
		if err != nil {
			kind, data = "error", []byte(`"the result can't be shown"`)
		}
		page.Invoke(kind, string(data))
	}
	var q playground.Request
	if err := json.Unmarshal([]byte(in), &q); err != nil {
		tell("error", "that isn't a request")
		return
	}
	result, err := playground.Run(ctx, q, func(s playground.Step) { tell("step", s) })
	if err != nil {
		tell("error", err.Error())
		return
	}
	tell("result", result)
}
