# Connect and install

Install the official Threadify SDK with the repository's package manager and keep one shared connection for the lifetime of the process.

## JavaScript / TypeScript

Install `@threadify/sdk` with the repo's lockfile package manager: `pnpm-lock.yaml` → `pnpm add @threadify/sdk`, `yarn.lock` → `yarn add @threadify/sdk`, `bun.lock`/`bun.lockb` → `bun add @threadify/sdk`, otherwise `npm install @threadify/sdk`.

```ts
import { Threadify } from '@threadify/sdk';

const { THREADIFY_ENGINE_URL, THREADIFY_API_KEY } = process.env;
if (!THREADIFY_ENGINE_URL || !THREADIFY_API_KEY) {
  throw new Error('Missing Threadify configuration');
}

// Connect once at startup; 3rd argument sets actorService on every step.
export const conn = await Threadify.connect(
  THREADIFY_ENGINE_URL,
  THREADIFY_API_KEY,
  'billing-service',
);

// Flush pending reports on shutdown (SIGINT/SIGTERM).
export async function closeThreadify() {
  await conn.close();
}
```

## Python

Install `threadify-sdk` (imported as `from threadify import ...`): `uv.lock` or `[tool.uv]` → `uv add threadify-sdk`, `poetry.lock` or `[tool.poetry]` → `poetry add threadify-sdk`, otherwise `pip install threadify-sdk` (and add to project dependencies).

> **Async pitfall:** `Threadify.connect(...)` and any `async def get_connection()` helper return a coroutine—always await the connection first (`conn = await get_connection()`, then `async with conn.step(...)` or `thread = await conn.thread(...)`). Never chain `await get_connection().thread(...)`.

```python
import os
from contextlib import asynccontextmanager
from threadify import Connection, Threadify

@asynccontextmanager
async def application_connection():
    # Connect once at startup (or use a lazy module-level singleton if the framework has no async lifespan).
    conn: Connection = await Threadify.connect(
        os.environ["THREADIFY_ENGINE_URL"],   # Engine base URL from env
        os.environ["THREADIFY_API_KEY"],      # Server-side API key from env
        service_name="billing-service",       # Shown as actorService on every step
    )
    try:
        yield conn
    finally:
        await conn.close()                    # Flush pending reports on shutdown
```

## Go

Install with `go get github.com/ThreadifyDev/go-sdk` and import it as `threadify`.

```go
// For a lazy process-lifetime singleton (sync.Once), always pass context.Background()
// rather than an individual request's ctx so request cancellation never tears down the shared connection.
conn, err := threadify.Connect(
    context.Background(),
    os.Getenv("THREADIFY_ENGINE_URL"),            // Engine base URL from env
    os.Getenv("THREADIFY_API_KEY"),               // Server-side API key from env
    threadify.WithServiceName("billing-service"), // Shown as actorService on every step
)
if err != nil {
    return err
}
defer conn.Close() // Flush pending reports on shutdown
```
