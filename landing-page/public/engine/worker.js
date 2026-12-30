// Runs PreScale away from the page, so that drawing can't disturb its timing.
importScripts("/engine/wasm_exec.js");

const go = new Go();
const ready = WebAssembly.instantiateStreaming(fetch("/engine/prescale.wasm"), go.importObject).then(({ instance }) => {
  go.run(instance);
  postMessage({ kind: "ready" });
});
ready.catch(() => postMessage({ kind: "broken" }));

onmessage = async ({ data }) => {
  await ready;
  prescaleRun(JSON.stringify(data.request), (kind, json) => postMessage({ id: data.id, kind, value: JSON.parse(json) }));
};
