/**
 * CSP 的唯一拼装点。
 *
 * 生产用 nonce + `strict-dynamic`：Next 会从请求头的 CSP 里取 nonce 注入自己的脚本；
 * 开发保留 `'unsafe-inline'`——Next 的 HMR / React Refresh 会注入内联脚本，nonce
 * 铺不到那些脚本上，强行收紧只会让本地开发白屏。
 *
 * `'unsafe-eval'` 是 Monaco 的代价；`worker-src blob:` 也是 Monaco 的 worker。
 * 这条 CSP 挡的是外部脚本注入与 object/iframe/base 劫持，不是完整的 XSS 防线。
 */

/** 后端端口。与 `lib/api.ts` 的 `API_PORT` 同源；换端口时 CSP 跟着换，不另写一份。 */
const API_PORT = process.env.NEXT_PUBLIC_API_PORT ?? "8000";
/** 共享市场 Go API 端口（与 `lib/market-api.ts` 同源）；含 HTTP 与 WS 协议。 */
const MARKET_API_PORT = process.env.NEXT_PUBLIC_MARKET_API_PORT ?? "8090";

export const API_ORIGINS =
  `http://127.0.0.1:${API_PORT} http://localhost:${API_PORT} ` +
  `http://*:${API_PORT} https://*:${API_PORT}`;

export const MARKET_API_ORIGINS =
  `http://127.0.0.1:${MARKET_API_PORT} http://localhost:${MARKET_API_PORT} ` +
  `http://*:${MARKET_API_PORT} https://*:${MARKET_API_PORT} ` +
  `ws://127.0.0.1:${MARKET_API_PORT} ws://localhost:${MARKET_API_PORT} ` +
  `ws://*:${MARKET_API_PORT} wss://*:${MARKET_API_PORT}`;

export type CspOptions = {
  nonce?: string;
  production: boolean;
};

export function buildCsp({ nonce, production }: CspOptions): string {
  if (production && !nonce) {
    throw new Error("production CSP requires a nonce");
  }
  const scriptSrc = production
    ? `script-src 'self' 'nonce-${nonce}' 'strict-dynamic' 'unsafe-eval' blob:`
    : "script-src 'self' 'unsafe-inline' 'unsafe-eval' blob:";
  return [
    "default-src 'self'",
    scriptSrc,
    "style-src 'self' 'unsafe-inline'",
    "img-src 'self' data: blob:",
    "font-src 'self' data:",
    `connect-src 'self' ${API_ORIGINS} ${MARKET_API_ORIGINS}`,
    "worker-src 'self' blob:",
    "frame-ancestors 'none'",
    "object-src 'none'",
    "base-uri 'self'",
    "form-action 'self'",
  ].join("; ");
}
