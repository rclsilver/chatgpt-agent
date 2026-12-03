// Deployment constants: the only place to change to point the extension at
// another service or identity provider.

/** Base URL of the chatgpt-agent service (no trailing slash). */
export const SERVICE_URL = "https://chatgpt-agent.betrancourt.net";

/** Keycloak realm issuer; endpoints come from its discovery document. */
export const OIDC_ISSUER = "https://sso.betrancourt.net/auth/realms/default";

/** Public Keycloak client (PKCE S256, no secret). */
export const OIDC_CLIENT_ID = "chatgpt-agent";
