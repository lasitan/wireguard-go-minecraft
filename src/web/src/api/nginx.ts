import { requestApi } from "./requestApi";
import type { NginxCert, NginxConfig, NginxView } from "../core/models";

/** Whole nginx surface: mother cards (with specs + last status) and certs. */
export function GetNginx(): Promise<NginxView> {
  return requestApi<NginxView>("/api/nginx");
}

/** Store one mother's spec. `enabled:false` keeps sites but stops nginx. */
export function PutNginxNode(nodeId: string, cfg: NginxConfig): Promise<NginxView> {
  return requestApi<NginxView>("/api/nginx/node?id=" + encodeURIComponent(nodeId), {
    method: "PUT",
    body: JSON.stringify(cfg),
  });
}

/** Forget this mother entirely (agent also removes its generated config). */
export function DeleteNginxNode(nodeId: string): Promise<NginxView> {
  return requestApi<NginxView>("/api/nginx/node?id=" + encodeURIComponent(nodeId), {
    method: "DELETE",
  });
}

export function PostNginxCert(name: string, certPem: string, keyPem: string): Promise<NginxCert> {
  return requestApi<NginxCert>("/api/nginx/certs", {
    method: "POST",
    body: JSON.stringify({ name, certPem, keyPem }),
  });
}

export function DeleteNginxCert(id: string): Promise<{ ok: boolean }> {
  return requestApi<{ ok: boolean }>("/api/nginx/certs?id=" + encodeURIComponent(id), {
    method: "DELETE",
  });
}
