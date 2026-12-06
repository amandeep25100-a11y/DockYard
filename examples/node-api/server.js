'use strict';
const http = require('node:http');
const fs = require('node:fs');
const os = require('node:os');

const version = fs.readFileSync('VERSION', 'utf8').trim();
const started = Date.now();

const server = http.createServer((req, res) => {
  const url = new URL(req.url, `http://${req.headers.host || 'localhost'}`);
  if (url.pathname === '/healthz') {
    res.writeHead(200, { 'content-type': 'text/plain' });
    res.end('ok\n');
    return;
  }
  if (url.pathname === '/version') {
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ service: 'node-api', version }));
    return;
  }
  if (url.pathname === '/work') {
    const ms = Math.min(Math.max(Number(url.searchParams.get('ms')) || 100, 1), 5000);
    const deadline = Date.now() + ms;
    let acc = 0;
    while (Date.now() < deadline) acc += 1;
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ worked_ms: ms, loops: acc }));
    return;
  }
  res.writeHead(200, { 'content-type': 'application/json' });
  res.end(JSON.stringify({
    service: 'node-api',
    version,
    uptime_seconds: Math.floor((Date.now() - started) / 1000),
    node: process.version,
    host: os.hostname(),
  }));
});

const port = Number(process.env.PORT) || 8080;
server.listen(port, '0.0.0.0', () => {
  console.log(`node-api ${version} listening on :${port}`);
});

for (const signal of ['SIGTERM', 'SIGINT']) {
  process.on(signal, () => {
    console.log(`${signal} received, closing server`);
    server.close(() => process.exit(0));
  });
}
