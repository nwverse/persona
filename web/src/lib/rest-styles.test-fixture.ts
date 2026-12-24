// A page with the first screen's part of the stylesheet, and a server for the whole file whose every answer the test
// gives (rest-styles.test.ts, views/missing-styles.test.tsx).
import { vi } from "vitest";

export const PART = '<link rel="stylesheet" href="./part.css" data-whole-href="./all.css">';

export interface Asked {
  url: string;
  priority: RequestPriority | undefined;
  /** Given up on by the page: the browser ends the request then. */
  dropped: () => boolean;
  fails: () => void;
  /** Answers, with a body that comes in pieces. */
  answers: (status?: number) => { more: () => void; end: () => void };
}

/** Takes fetch's place. `asked`: every request so far; `out`: the one without an end yet. */
export function stylesServer() {
  const asked: Asked[] = [];
  let out: Asked | undefined;
  vi.stubGlobal("fetch", (url: string, { signal, priority }: RequestInit) => new Promise<Response>((resolve, reject) => {
    let body: ReadableStreamDefaultController<Uint8Array> | undefined;
    const request: Asked = {
      url,
      priority,
      dropped: () => signal!.aborted,
      fails: () => {
        out = undefined;
        const error = new TypeError("Failed to fetch");
        if (body) body.error(error);
        else reject(error);
      },
      answers: (status = 200) => {
        resolve(new Response(new ReadableStream<Uint8Array>({ start: (c) => void (body = c) }), { status }));
        return {
          more: () => body!.enqueue(new Uint8Array(1)),
          end: () => {
            out = undefined;
            body!.close();
          },
        };
      },
    };
    signal!.addEventListener("abort", () => {
      if (out === request) request.fails();
    });
    asked.push((out = request));
  }));
  const link = () => document.head.querySelector<HTMLLinkElement>('link[href="./all.css"]');
  return {
    asked,
    out: () => out,
    link,
    /** Once the download is through: the browser applies the file. */
    applies: () => link()!.onload!(new Event("load")),
  };
}
