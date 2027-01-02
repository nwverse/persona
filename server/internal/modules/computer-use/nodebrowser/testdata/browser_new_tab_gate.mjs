// Runs one wrapped browser.call script once per line of stdin, each time against a first tab that starts as the line
// says: {"url", "history"}. history is what Page.getNavigationHistory answers; "throws": true makes it fail instead.
// Answers one line for each: {"result": the script's result, "touched": whether the internal page was scripted}.
import { readFileSync } from "node:fs";
import { createInterface } from "node:readline";

const source = readFileSync(process.argv[2], "utf8");
const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
const print = console.log.bind(console);
const MARK = "@@persona-browser@@";

for await (const line of createInterface({ input: process.stdin })) {
  const start = JSON.parse(line);
  let current = start.url;
  let touched = false;
  const page = {
    targetId: "main",
    url: async () => current,
    title: async () => "",
    goto: async (url) => { current = url; },
    evaluate: async () => { touched ||= current.startsWith("chrome"); return null; },
    events: async () => [],
    cdp: async (method) => {
      if (method !== "Page.getNavigationHistory") return {};
      if (start.throws) throw new Error("no history");
      return start.history;
    },
  };
  const task = { page: () => page, newPage: async () => page };
  globalThis.taskSpace = async () => task;
  delete globalThis.claimTaskSpace;
  delete globalThis.takeOverTaskSpace;
  let result = null;
  console.log = (text) => { if (String(text).startsWith(MARK)) result = JSON.parse(String(text).slice(MARK.length)); };
  await new AsyncFunction(source)();
  print(JSON.stringify({ result, touched }));
}
