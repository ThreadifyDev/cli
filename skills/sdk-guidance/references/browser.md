# Browser instrumentation

Instrument browser flows with `@threadify/sdk/browser` using short-lived grants minted by your backend (never put `THREADIFY_API_KEY` in browser code).

## Minting a grant and recording steps

Have your backend authorize the user/order, mint a short-lived grant via the native SDK (`conn.createBrowserToken` / `thread.createBrowserToken` / `Threadify.createBrowserToken` in Node, `conn.create_browser_token` / `thread.create_browser_token` / `Threadify.create_browser_token` in Python, or `conn.CreateBrowserToken` / `thread.CreateBrowserToken` / `threadify.CreateBrowserToken` in Go; allowed actions include `startThread`, `recordThreadEvent`, `can`, `waitFor`, `addRefs`, `attachRulebook`, `closeThread`, `threadEnd`), and return only `{ token, expires_at }` to the browser:

```ts
// Backend route (Node / TypeScript)
const grant = await conn.createBrowserToken({
  origin: 'https://app.example.com',
  threadKeys: [`order:${orderId}`],
});
// Return grant ({ token, expires_at }) as JSON to the signed-in browser session.
```

```python
# Backend route (Python)
grant = await conn.create_browser_token(
    "https://app.example.com",
    thread_keys=[f"order:{order_id}"],
)
# Return grant.to_dict() ({"token": ..., "expires_at": ...}) as JSON.
```

```go
// Backend handler (Go)
grant, err := conn.CreateBrowserToken(ctx, threadify.BrowserTokenOptions{
	Origin:     "https://app.example.com",
	ThreadKeys: []string{"order:" + orderID},
})
// Encode grant ({"token": "...", "expires_at": "..."}) as JSON.
```

```ts
import { ThreadifyBrowser } from '@threadify/sdk/browser';

const conn = await ThreadifyBrowser.connect(engineUrl, {
  getAccessToken: async () => {
    const res = await fetch(`/api/orders/${orderId}/threadify-grant`, { method: 'POST' });
    if (!res.ok) throw new Error('Could not obtain a browser grant');
    return res.json();
  },
});

// Way 1: report an action directly on the authorized thread key.
export async function onCheckout() {
  return conn.step(`order:${orderId}`, 'order_placed', () => placeOrder(orderId));
}
```

## Auto-capturing marked UI elements

Share the connection within the authorized session. If you want to capture DOM elements marked with `data-threadify-step`, open the thread once and pass it to `ThreadifyBrowser.autoCapture`, then stop capture and close the connection on teardown:

```ts
const thread = await conn.thread(`order:${orderId}`);
const capture = ThreadifyBrowser.autoCapture({ thread });
// On unmount / teardown:
capture.stop();
await conn.close();
```
