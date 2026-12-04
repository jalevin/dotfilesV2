import { homedir } from "node:os";
import { basename, relative, sep } from "node:path";
import type { ContextUsage, ExtensionAPI, SessionEntry, Theme, ThemeColor } from "@earendil-works/pi-coding-agent";
import { colorToRgb, rgbColor, stripTerminalSequences, truncateToWidth, visibleWidth } from "@earendil-works/pi-tui";

const plain = (text: string) => stripTerminalSequences(text).replace(/\p{Cc}/gu, " ");

export function directoryLabel(cwd: string, home: string): string {
  const withinHome = relative(home, cwd);
  if (withinHome === "") return "~";
  return withinHome !== ".." && !withinHome.startsWith(`..${sep}`) && !withinHome.startsWith(sep)
    ? `~${sep}${withinHome}` : cwd;
}

type FooterDetails = {
  cwd: string;
  home: string;
  branch: string | null;
  model: string;
  effort: string;
  usage?: ContextUsage;
  estimatedCost?: number;
  sessionId?: string;
};

export function estimatedSessionCost(entries: readonly SessionEntry[]): number {
  let total = 0;
  for (const entry of entries) {
    const usage = entry.type === "usage" || entry.type === "compaction" || entry.type === "branch_summary"
      ? entry.usage
      : entry.type === "message" && (entry.message.role === "assistant" || entry.message.role === "toolResult")
        ? entry.message.usage : undefined;
    const cost = usage?.cost.total;
    if (cost !== undefined && Number.isFinite(cost)) total += cost;
  }
  return total;
}

type FooterTheme = Pick<Theme, "fg" | "style" | "colors">;

function accent(theme: FooterTheme, token: ThemeColor, text: string): string {
  const { r, g, b } = colorToRgb(theme.colors[token]);
  // Codex softens syntax-derived status colors to 85% saturation, without dimming.
  const luma = Math.floor((77 * r + 150 * g + 29 * b) / 256);
  const soften = (channel: number) => Math.floor((channel * 85 + luma * 15 + 50) / 100);
  return theme.style(text, { fg: rgbColor(soften(r), soften(g), soften(b)) });
}

export function renderFooter(width: number, data: FooterDetails, theme: FooterTheme): string {
  if (width < 1) return "";
  const padding = width > 3 ? 1 : 0;
  const available = width - padding * 2;
  const percent = data.usage?.percent;
  const known = percent !== undefined && percent !== null;
  const context = `Context ${known ? `${Math.max(0, 100 - Math.round(percent))}%` : "?"} left`;
  const contextColor = known && percent >= 90 ? "error" : known && percent >= 70 ? "warning" : undefined;
  const joiner = theme.fg("dim", " · ");
  const details = [
    data.branch ? accent(theme, "syntaxFunction", plain(data.branch)) : theme.fg("muted", "no branch"),
    accent(theme, "syntaxType", `${plain(data.model)}/${plain(data.effort)}`),
    contextColor ? theme.fg(contextColor, context) : accent(theme, "syntaxNumber", context),
  ].join(joiner);
  const cost = accent(theme, "syntaxKeyword", `~$${data.estimatedCost === undefined ? "?" : data.estimatedCost.toFixed(3)}`);
  // First eight characters identify the session for `pi --session <id>`.
  const session = data.sessionId ? joiner + theme.fg("muted", plain(data.sessionId.slice(0, 8))) : "";
  const trailing = details + joiner + cost + session;
  let directory = plain(directoryLabel(data.cwd, data.home));
  const fixedWidth = visibleWidth(joiner + trailing);
  if (fixedWidth + visibleWidth(directory) > available) directory = plain(basename(data.cwd) || data.cwd);
  const directoryBudget = available - fixedWidth;
  let line = directoryBudget > 0
    ? accent(theme, "syntaxString", truncateToWidth(directory, directoryBudget)) + joiner + trailing
    : trailing;
  // On very narrow panes preserve the trailing estimate when it fits.
  if (visibleWidth(line) > available && available > visibleWidth(cost + joiner) + 4) {
    line = truncateToWidth(details, available - visibleWidth(cost + joiner)) + joiner + cost;
  }
  return " ".repeat(padding) + truncateToWidth(line, available) + " ".repeat(padding);
}

export default function statusline(pi: ExtensionAPI) {
  pi.on("session_start", (_event, ctx) => {
    if (ctx.mode !== "tui") return;
    ctx.ui.setFooter((tui, _theme, footerData) => {
      const unsubscribe = footerData.onBranchChange(() => tui.requestRender());
      let costKey: string | undefined;
      let estimatedCost = 0;
      return {
        dispose: unsubscribe,
        invalidate() {},
        render(width: number): string[] {
          const key = `${ctx.sessionManager.getSessionId()}:${ctx.sessionManager.getLeafId()}`;
          if (key !== costKey) {
            estimatedCost = estimatedSessionCost(ctx.sessionManager.getEntries());
            costKey = key;
          }
          const line = renderFooter(width, {
            cwd: ctx.sessionManager.getCwd(), home: homedir(), branch: footerData.getGitBranch(),
            model: ctx.model?.id ?? "no model", effort: pi.getThinkingLevel(),
            usage: ctx.getContextUsage(),
            estimatedCost, sessionId: ctx.sessionManager.getSessionId(),
          }, ctx.ui.theme);
          const statuses = [...footerData.getExtensionStatuses()].sort(([a], [b]) => a.localeCompare(b))
            .map(([, text]) => truncateToWidth(ctx.ui.theme.fg("dim", plain(text)), Math.max(0, width)));
          return [line, ...statuses, ""];
        },
      };
    });
  });
}
