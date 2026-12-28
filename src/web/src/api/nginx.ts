import { requestApi } from "./requestApi";
import { state } from "../core/state";
import type { NginxAcmePolicy, NginxConfig, NginxView } from "../core/models";

/** Whole nginx surface: cards (with specs + last status), certs and the
 * ACME policy that decides whether auto certificates are available. */
export function GetNginx(): Promise<NginxView> {
  return requestApi<NginxView>("/api/nginx");
}

/** Store one card's spec. `enabled:false` keeps sites but stops nginx. */
export function PutNginxNode(nodeId: string, cfg: NginxConfig): Promise<NginxView> {
  return requestApi<NginxView>("/api/nginx/node?id=" + encodeURIComponent(nodeId), {
    method: "PUT",
    body: JSON.stringify(cfg),
  });
}

/** Store the global automatic-certificate policy. Cards receive it with their
 * next spec, so one save re-renders the whole panel. */
export function PutNginxAcme(policy: NginxAcmePolicy): Promise<NginxView> {
  return requestApi<NginxView>("/api/nginx/acme", {
    method: "PUT",
    body: JSON.stringify(policy),
  });
}

/** Forget this card entirely (agent also removes its generated config). */
export function DeleteNginxNode(nodeId: string): Promise<NginxView> {
  return requestApi<NginxView>("/api/nginx/node?id=" + encodeURIComponent(nodeId), {
    method: "DELETE",
  });
}

/** Send one card's sudo password so an agent without root can elevate itself.
 * The password is passed straight through to that agent and never stored. */
export function PostNginxSudo(nodeId: string, password: string): Promise<{ message: string }> {
  return requestApi<{ message: string }>("/api/nginx/sudo", {
    method: "POST",
    body: JSON.stringify({ id: nodeId, password }),
  });
}

/**
 * Certificates are issued by the cards' built-in ACME client, so the library
 * is read-only apart from deleting. There is no upload path on purpose: the
 * private key never travels from the browser.
 */
export function DeleteNginxCert(id: string): Promise<{ ok: boolean }> {
  return requestApi<{ ok: boolean }>("/api/nginx/certs?id=" + encodeURIComponent(id), {
    method: "DELETE",
  });
}

/**
 * Download one certificate as a zip (fullchain.pem + privkey.pem + README).
 * Auth is a bearer token, so a plain anchor cannot be used: fetch with the
 * header, then hand the blob to a temporary link.
 */
export async function DownloadNginxCert(id: string, name: string): Promise<void> {
  const headers: Record<string, string> = {};
  if (state.token) headers.Authorization = "Bearer " + state.token;
  const res = await fetch("/api/nginx/certs?id=" + encodeURIComponent(id), { headers });
  if (!res.ok) {
    const text = await res.text();
    let message = res.statusText;
    try {
      message = (JSON.parse(text) as { error?: string }).error || message;
    } catch {
      message = text || message;
    }
    throw new Error(message);
  }
  const blob = await res.blob();
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = (name || "certificate") + ".zip";
  document.body.appendChild(a);
  a.click();
  a.remove();
  // Give Safari a tick before revoking, otherwise the download aborts.
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}