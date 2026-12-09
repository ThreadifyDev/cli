#!/usr/bin/env node
/**
 * Sends standard OTLP/HTTP protobuf traces to http://localhost:8080/v1/traces.
 * Zero external dependencies — uses Node's built-in fetch and standard OTLP protobuf encoding.
 *
 * Usage:
 *   THREADIFY_API_KEY=tf_... node scripts/send-otel.mjs
 *   node scripts/send-otel.mjs --api-key tf_... --url http://localhost:8080/v1/traces --count 3
 *   node scripts/send-otel.mjs --api-key tf_... --loop --interval 2000
 */

import crypto from 'node:crypto';

// --- Minimal standard OTLP/protobuf wire encoder ---
function varint(n) {
  let v = BigInt(n);
  const out = [];
  while (v >= 0x80n) {
    out.push(Number((v & 0x7fn) | 0x80n));
    v >>= 7n;
  }
  out.push(Number(v));
  return Buffer.from(out);
}
const tag = (field, wireType) => varint((field << 3) | wireType);
const bytesField = (field, buf) => (buf.length ? Buffer.concat([tag(field, 2), varint(buf.length), buf]) : Buffer.alloc(0));
const stringField = (field, str) => (str ? bytesField(field, Buffer.from(str, 'utf8')) : Buffer.alloc(0));
const varintField = (field, n) => Buffer.concat([tag(field, 0), varint(n)]);
function fixed64Field(field, bigIntVal) {
  const b = Buffer.alloc(8);
  b.writeBigUInt64LE(BigInt(bigIntVal), 0);
  return Buffer.concat([tag(field, 1), b]);
}

function encodeAnyValue(val) {
  if (typeof val === 'boolean') return varintField(2, val ? 1 : 0);
  if (typeof val === 'number' && Number.isInteger(val)) return varintField(3, val);
  return stringField(1, String(val));
}

function encodeKV(key, val) {
  return Buffer.concat([stringField(1, key), bytesField(2, encodeAnyValue(val))]);
}

function encodeSpan(s) {
  const parts = [
    bytesField(1, s.traceId),
    bytesField(2, s.spanId),
    s.parentSpanId ? bytesField(4, s.parentSpanId) : Buffer.alloc(0),
    stringField(5, s.name),
    varintField(6, s.kind ?? 2), // 2 = SERVER
    fixed64Field(7, s.startNanos),
    fixed64Field(8, s.endNanos),
    ...Object.entries(s.attributes ?? {}).map(([k, v]) => bytesField(9, encodeKV(k, v))),
    bytesField(15, varintField(3, s.error ? 2 : 1)), // Status: 1=OK, 2=ERROR
  ];
  return Buffer.concat(parts);
}

function encodeResourceSpans(serviceName, spans) {
  const resource = bytesField(1, encodeKV('service.name', serviceName));
  const scope = Buffer.concat([stringField(1, 'send-otel-demo'), stringField(2, '1.0.0')]);
  const scopeSpans = Buffer.concat([
    bytesField(1, scope),
    ...spans.map(s => bytesField(2, encodeSpan(s))),
  ]);
  return Buffer.concat([bytesField(1, resource), bytesField(2, scopeSpans)]);
}

function encodeExportTraceRequest(resourceSpans) {
  return Buffer.concat(resourceSpans.map(rs => bytesField(1, rs)));
}

// --- Sample realistic OTel traces ---
function buildSamplePayload(seq) {
  const nowNanos = BigInt(Date.now()) * 1_000_000n;
  const orderId = `ord-${1000 + seq}`;
  const customerId = `cust-${(seq % 5) + 1}`;

  // Trace 1: checkout service (HTTP route + sibling span + health noise)
  const checkoutTrace = crypto.randomBytes(16);
  const rootSpan = crypto.randomBytes(8);
  const validateSpan = crypto.randomBytes(8);
  const healthTrace = crypto.randomBytes(16);

  // Trace 2: payments service (marked span via threadify.step_name)
  const paymentTrace = crypto.randomBytes(16);

  // Trace 3: shipping service (separate trace sharing the same order.id)
  const shippingTrace = crypto.randomBytes(16);

  return encodeExportTraceRequest([
    encodeResourceSpans('checkout', [
      {
        traceId: checkoutTrace,
        spanId: rootSpan,
        name: 'POST',
        startNanos: nowNanos,
        endNanos: nowNanos + 45_000_000n,
        attributes: {
          'http.request.method': 'POST',
          'http.route': '/orders/{id}',
          'order.id': orderId,
          'customer.id': customerId,
          'http.response.status_code': 201,
        },
      },
      {
        traceId: checkoutTrace,
        spanId: validateSpan,
        parentSpanId: rootSpan,
        name: 'validate_cart',
        startNanos: nowNanos + 5_000_000n,
        endNanos: nowNanos + 20_000_000n,
        attributes: {
          'cart.items': 3,
        },
      },
      {
        traceId: healthTrace,
        spanId: crypto.randomBytes(8),
        name: `GET /health/${seq}`,
        startNanos: nowNanos + 1_000_000n,
        endNanos: nowNanos + 2_000_000n,
        attributes: {
          'http.request.method': 'GET',
          'http.route': '/health',
        },
      },
    ]),
    encodeResourceSpans('payments', [
      {
        traceId: paymentTrace,
        spanId: crypto.randomBytes(8),
        name: 'stripe.charge',
        startNanos: nowNanos + 50_000_000n,
        endNanos: nowNanos + 120_000_000n,
        attributes: {
          'order.id': orderId,
          'payment.amount': 4999,
          'payment.currency': 'USD',
          'threadify.step_name': 'charge_card',
        },
      },
    ]),
    encodeResourceSpans('shipping', [
      {
        traceId: shippingTrace,
        spanId: crypto.randomBytes(8),
        name: `POST /shipments/${crypto.randomUUID()}`,
        startNanos: nowNanos + 150_000_000n,
        endNanos: nowNanos + 190_000_000n,
        attributes: {
          'order.id': orderId,
          'carrier': 'ups',
        },
      },
    ]),
  ]);
}

// --- CLI args ---
function parseArgs(argv) {
  const opts = {
    url: process.env.OTEL_EXPORTER_OTLP_TRACES_ENDPOINT || 'http://localhost:8080/v1/traces',
    apiKey: process.env.THREADIFY_API_KEY || '',
    count: 1,
    loop: false,
    intervalMs: 2000,
    dumpHex: false,
  };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === '--url' && argv[i + 1]) opts.url = argv[++i];
    else if (arg === '--api-key' && argv[i + 1]) opts.apiKey = argv[++i];
    else if (arg === '--count' && argv[i + 1]) opts.count = Math.max(1, Number(argv[++i]) || 1);
    else if (arg === '--loop') opts.loop = true;
    else if (arg === '--interval' && argv[i + 1]) opts.intervalMs = Math.max(100, Number(argv[++i]) || 2000);
    else if (arg === '--dump-hex') opts.dumpHex = true;
    else if (arg === '-h' || arg === '--help') {
      console.log(`Usage: THREADIFY_API_KEY=<key> node scripts/send-otel.mjs [options]
  --url <url>         OTLP/HTTP endpoint (default: http://localhost:8080/v1/traces)
  --api-key <key>     API key for X-API-Key header (or set THREADIFY_API_KEY)
  --count <n>         Number of batches to send (default: 1)
  --loop              Keep sending batches until Ctrl+C
  --interval <ms>     Delay between batches in ms (default: 2000)`);
      process.exit(0);
    }
  }
  return opts;
}

async function sendOnce(opts, seq) {
  const body = buildSamplePayload(seq);
  if (opts.dumpHex) {
    process.stdout.write(body.toString('hex'));
    return;
  }
  const headers = { 'Content-Type': 'application/x-protobuf' };
  if (opts.apiKey) headers['X-API-Key'] = opts.apiKey;

  const res = await fetch(opts.url, { method: 'POST', headers, body });
  const filtered = res.headers.get('x-threadify-filtered-spans');
  const text = Buffer.from(await res.arrayBuffer()).toString('utf8');
  console.log(
    `[batch #${seq}] POST ${opts.url} -> ${res.status}${filtered !== null ? ` (filtered=${filtered})` : ''}${
      !res.ok && text ? ` ${text}` : ''
    }`,
  );
  if (!res.ok) process.exitCode = 1;
}

const opts = parseArgs(process.argv.slice(2));
if (!opts.dumpHex && !opts.apiKey) {
  console.error('Error: set THREADIFY_API_KEY or pass --api-key <key>');
  process.exit(1);
}

let seq = 1;
do {
  await sendOnce(opts, seq++);
  if (opts.loop || seq <= opts.count) {
    await new Promise(r => setTimeout(r, opts.intervalMs));
  }
} while (opts.loop || seq <= opts.count);
