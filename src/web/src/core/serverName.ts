/**
 * server_name is a technical nginx field, not a display name: it only accepts
 * hostname characters. Card names are free text (usually Chinese), so seeding a
 * new site from a card name is rejected by the Master with
 * `invalid server_name "..."` and the install never happens. New sites start
 * empty instead of borrowing another name.
 *
 * Keep this file mirroring `src/core/nginx.go` (`reName`, 20 names, 253 chars):
 * the check is here so the operator sees the problem in the form instead of in
 * a failed install.
 */

const NAME_RE = /^[A-Za-z0-9.*_~-]{1,253}$/;
const MAX_NAMES = 20;

/** Names the site may answer to, in the order the operator wrote them. */
export function serverNames(value: string): string[] {
  return String(value || "")
    .trim()
    .split(/\s+/)
    .filter(Boolean);
}

/** The first token nginx would refuse, or "" when the whole value is usable. */
export function badServerName(value: string): string {
  const names = serverNames(value);
  if (names.length === 0) return "空名称";
  if (names.length > MAX_NAMES) return String(names[MAX_NAMES]);
  return names.find((n) => !NAME_RE.test(n)) || "";
}