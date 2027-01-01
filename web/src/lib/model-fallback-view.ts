// What a model's fallback or refusal shows, for the notices that load on demand.
// Kept apart so that the first screen, which reads only the other file, does not carry it.
import { publicRefusal } from "./refusal-public";
import type { ModelRefusal, Session } from "./types";
import { recoveryCause, type FallbackView } from "./model-fallback";

/** What the card shows for a session, or null when it has no active refusal fallback. */
export function fallbackView(s: Pick<Session, "model_fallback" | "model_restore" | "turn_error" | "unlisted">): FallbackView | null {
  if (s.unlisted) return null;
  const f = s.model_fallback;
  if (!f || f.subtype !== "model_refusal_fallback" || !f.fallback_model) return null;
  const pending = s.model_restore?.state === "next_start";
  return {
    original: f.original_model ?? "",
    fallback: f.fallback_model,
    error: s.turn_error ?? "",
    pending,
    target: pending ? (s.model_restore?.to ?? "") : "",
    cause: recoveryCause(f.category),
    returning: f.recovery_returning ? (f.original_model ?? "") : undefined,
  };
}

/** A refusal notice's facts in the order they are shown: the public record only (lib/refusal-public.ts), the refusal's
 *  words last and untouched. Whatever else an older hub sent (its "raw" line) is never read. */
export function refusalFacts(r: ModelRefusal): { original?: string; fallback?: string; category?: string; scope?: string; explanation?: string; text?: string } {
  const p = publicRefusal(r);
  return {
    original: p.original_model,
    fallback: p.fallback_model,
    category: p.category,
    scope: p.scope,
    explanation: p.explanation,
    text: p.text?.trim() ? p.text : undefined,
  };
}
