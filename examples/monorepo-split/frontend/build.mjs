// Dependency-free static build: copies the source page into dist/ so the
// generated container has a real frontend to serve.
import { cp, mkdir, readFile, writeFile } from "node:fs/promises";

const out = new URL("./dist/", import.meta.url);
await mkdir(new URL("./assets/", out), { recursive: true });

const source = await readFile(new URL("./src/index.html", import.meta.url), "utf8");
await writeFile(new URL("./index.html", out), source);
await writeFile(
  new URL("./assets/app.css", out),
  "body{font-family:system-ui,sans-serif;background:#111417;color:#e7eaee;padding:2rem}" +
    "h1{font-weight:600;font-size:1.1rem}code{color:#8fb4d9}\n",
);
await cp(new URL("./src/", import.meta.url), new URL("./assets/src/", out), { recursive: true });

console.log("built dist/index.html");
