// What to do about a turn that ended on a model error, in words: the title, the line under it and the button of its error
// card (views/chat/Lines.tsx, views/chat/ModelPill.tsx). Only such a card reads it, so it is a chunk of its own, asked
// for once the first screen is drawn (views/after-paint.tsx turnErrorHelp).
import { t } from "../i18n";
import type { TurnFix } from "./readiness";

/** A turn that ended on a model error the user must fix: the card's title and its button (4.4 "Model error"). A model
 *  the chat can't run is fixed by picking another one for it (`pick_model`), not by adding a provider; a gateway that
 *  refused on-demand tool loading gets a retry, in words that promise nothing more: a current node sends that gateway
 *  every tool from then on, an older one does not, and the card can't tell which runs the chat. */
export function turnErrorFix(code: string | undefined, launcher?: string): TurnFix | null {
  const name = launcher?.trim() || undefined;
  const title = (key: string) => name ? `${name} · ${t(key)}` : t(key);
  switch (code) {
    case "not_logged_in":
      // The built-in Claude launcher has its own sign-in path. Another launcher gets guidance naming it, and without
      // launcher metadata the card must not assume Claude Code (#10918; keeps #9366's words for `claude`).
      if (name && name.toLowerCase() !== "claude") {
        return { title: title("lib-readiness.turn_not_logged_in_other"), detail: t("lib-readiness.turn_not_logged_in_other_detail", { launcher: name }), action: "connect_model", launcher: name };
      }
      if (!name) {
        return { title: t("lib-readiness.turn_not_logged_in_other"), detail: t("lib-readiness.turn_not_logged_in_generic_detail"), action: "connect_model" };
      }
      return { title: title("lib-readiness.turn_not_logged_in"), detail: t("lib-readiness.turn_not_logged_in_detail"), action: "connect_model", launcher: name };
    case "auth_failed":
      return { title: title("lib-readiness.turn_auth_failed"), detail: t("lib-readiness.turn_auth_failed_detail"), action: "edit_provider", launcher: name };
    case "model_route":
      return { title: title("lib-readiness.turn_model_route"), detail: t("lib-readiness.turn_model_route_detail"), action: "pick_model", launcher: name };
    case "tool_search_unsupported":
      return { title: t("lib-readiness.turn_tool_search_unsupported"), detail: t("lib-readiness.turn_tool_search_unsupported_detail"), action: "retry" };
    case "safeguards":
    case "upstream_invalid_argument": {
      // The model service refused one request with its bare generic 400: nothing to set up, and no tier continues it by
      // itself. Another model for this chat (its own panel), or simply another try; never model_route's card.
      // A safeguards refusal (#38992) is the same choice, but its other try sends the message again. No model is named.
      const resend = code === "safeguards";
      return { title: title(resend ? "lib-api-errors.safeguards" : "lib-readiness.turn_upstream_invalid_argument"),
        detail: t(resend ? "lib-readiness.turn_safeguards_detail" : "lib-readiness.turn_upstream_invalid_argument_detail"),
        action: "pick_model", launcher: name, label: t("lib-readiness.turn_upstream_invalid_argument_switch"), retry: true, resend };
    }
  }
  return null;
}
