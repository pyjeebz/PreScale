# buggy-checkout-agent

A small shop server with three bugs planted on purpose. With one customer, everything works. It is the example PreScale is tested against.

It runs offline. The payment, order, stock and AI services are pretend ones inside the same program, so nothing here can charge a card or use a paid API.

## Run it

```bash
go run ./examples/buggy-checkout-agent
```

In another terminal:

```bash
curl -d '{"cart_id":"cart_1","email":"ada@example.com","sku":"mug-blue","amount_cents":1800}' http://127.0.0.1:8080/checkout
curl -d '{"question":"Is the blue mug in stock?"}' http://127.0.0.1:8080/agent
curl http://127.0.0.1:9099/stats
```

`/stats` shows what the services were asked to do.

## The bugs

| Bug | Where | What goes wrong | The fix |
| --- | --- | --- | --- |
| 1. Duplicate order | `createOrder` in `checkout.go` | The order service is slow, so the shop times out and tries again. The first order was already made. | Send the same `Idempotency-Key` on every try |
| 2. Retry storm | `charge` in `checkout.go` | On "too many requests" it asks again at once, up to 12 times. | Wait as long as `Retry-After` says, and stop after 2 or 3 tries |
| 3. Runaway agent | `runAgent` in `agent.go` | When a tool fails, the model isn't told, so it asks for the same tool up to 25 times. | Send the error back as a tool result, and stop after a few failures |

Bug 1 also appears when the same checkout is delivered twice.

`go test ./examples/buggy-checkout-agent` checks that all three bugs are still there.

## Find them with PreScale

Build both:

```bash
go build -o prescale ./cmd/prescale && go build -o shop ./examples/buggy-checkout-agent
```

Then record each request once. `record` waits until you send the request to port 19090, so do that in a second terminal:

```bash
./prescale record -- ./shop
```

```bash
curl -d '{"cart_id":"cart_1","sku":"mug-blue","amount_cents":1800}' http://127.0.0.1:19090/checkout
```

Start `record` again for the agent:

```bash
./prescale record -- ./shop
```

```bash
curl -d '{"question":"Is the blue mug in stock?"}' http://127.0.0.1:19090/agent
```

| Bug | Command | Result |
| --- | --- | --- |
| 1 | `./prescale amplify --flow checkout --faults webhook-dup` | Breaks at 1 copy, `duplicate_side_effect` on `POST /v1/orders` |
| 2 | `./prescale amplify --flow checkout --at 100x` | Breaks at 11 copies, `retry_amplification` on `POST /v1/charges` |
| 3 | `./prescale amplify --flow agent --faults server-error` | Breaks at 1 copy, `agent_loop_runaway` for the tool `check_stock` |

Each one prints a seed. Fix the bug, build the shop again, and run `./prescale replay --seed <seed>`.

## Settings

`PAYMENTS_URL`, `ORDERS_URL`, `INVENTORY_URL` and `LLM_URL` point the shop at other services. `-addr` and `-fake-addr` change the ports.
