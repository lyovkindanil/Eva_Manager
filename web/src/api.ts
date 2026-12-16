// Ответы API панели (internal/server). Вход — cookie сессии; изменяющие
// запросы несут заголовок X-Eva-Request (защита от CSRF).

// Сервер: этот (is_local) или с агентом. Состояние у агента — по
// последнему обмену с панелью (раз в 30 секунд и после изменений).
export type Node = {
  id: string;
  name: string;
  address: string;
  is_local: boolean;
  agent_port?: number;
  traffic_used: number;
  created_at: string;
  online: boolean;
  last_seen?: string;
  error?: string;
  apply_error?: string;
  sync_error?: string;
  agent_version?: string;
  xray?: XrayStatus;
  awg: AWGStatus[];
  // Сертификаты Let's Encrypt инбаундов сервера.
  certs: CertStatus[];
  inbounds: number;
  awg_count: number;
};

// Сертификат Let's Encrypt домена: выпущен (not_after) или ошибка и время
// следующей попытки.
export type CertStatus = { domain: string; not_after?: string; error?: string; retry?: string };

// Как поставить агента: ключ и готовые команды.
export type Install = { key: string; port: number; script: string; docker: string };

export type NodeWithInstall = Node & { install: Install };

export type XrayStatus = {
  installed: boolean;
  version?: string;
  running: boolean;
  pid?: number;
  since?: string;
  last_error?: string;
  problem?: string;
  api: boolean;
  uptime_s?: number;
};

// Интерфейс AmneziaWG: процесс awg-run на сервере.
export type AWGStatus = {
  id: string;
  name: string;
  iface: string;
  running: boolean;
  problem?: string;
};

export type Status = {
  version: string;
  database: { dialect: "sqlite" | "postgres"; schema: number };
  xray: XrayStatus;
  awg: AWGStatus[];
  nodes: Node[];
};

export type UserStatus = "active" | "disabled" | "expired" | "limited";

export type User = {
  id: string;
  name: string;
  uuid: string;
  sub_token: string;
  traffic_limit: number;
  traffic_used: number;
  expires_at: string; // "0001-01-01T00:00:00Z" — бессрочно
  status: UserStatus;
  note: string;
  created_at: string;
};

export type Access = { kind: "vless" | "hysteria2" | "awg" | "wireguard"; name: string; link: string; awg?: string };

export type UserView = User & { access: Access[]; sub_url: string };

export type TrafficDay = { day: string; uplink: number; downlink: number };

export type Inbound = {
  id: string;
  node_id: string;
  name: string;
  protocol: string;
  port: number;
  host: string;
  enabled: boolean;
  dest: string;
  public_key: string;
  short_id: string;
  encryption: boolean;
  fingerprint: string;
  network: "tcp" | "udp";
  // Hysteria2
  obfs?: boolean;
  masquerade?: string;
  // Hysteria2 и VLESS TLS: самоподписанный сертификат (отпечатки) или Let's Encrypt.
  cert_sha256?: string;
  key_sha256?: string;
  acme?: boolean;
  // VLESS TLS
  transport?: "tcp" | "ws" | "grpc";
  path?: string;
  service_name?: string;
};

export type AWG = {
  id: string;
  node_id: string;
  name: string;
  iface: string;
  port: number;
  host: string;
  enabled: boolean;
  subnet: string;
  mtu: number;
  dns: string;
  public_key: string;
  // plain — обычный WireGuard без маскировки AmneziaWG.
  plain: boolean;
  running: boolean;
  problem?: string;
};

// Дополнительный конфиг Xray («для опытных») и итоговый конфиг сервера панели.
export type XrayCustom = { custom: string; help: string; config: string; error?: string };

// Изменение инбаунда: запись в базе есть всегда, applied — дошло ли до ядра.
export type ApplyResult<T> = { item?: T; applied: boolean; error?: string };

export type Settings = { sub_url: string; sub_url_from_env: boolean };

export type Me = { username: string; via: "session" | "token" };

// Unauthorized — нужен вход.
export class Unauthorized extends Error {}

async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = { Accept: "application/json" };
  if (method !== "GET") headers["X-Eva-Request"] = "1";
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const r = await fetch(path, {
    method,
    headers,
    credentials: "same-origin",
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const data = await r.json().catch(() => null);
  if (r.status === 401) {
    // Сессия кончилась посреди работы — App покажет вход.
    if (path !== "/api/me" && path !== "/api/login") window.dispatchEvent(new Event("eva-unauthorized"));
    throw new Unauthorized(data?.error ?? "нужен вход");
  }
  if (!r.ok) throw new Error(data?.error ?? `HTTP ${r.status}`);
  return data as T;
}

const get = <T>(p: string) => call<T>("GET", p);

export const api = {
  status: () => get<Status>("/api/status"),
  xrayLogs: () => get<{ lines: string[] }>("/api/xray/logs"),

  setupNeeded: () => get<{ needed: boolean }>("/api/setup"),
  setup: (username: string, password: string, token: string) =>
    call<Me>("POST", "/api/setup", { username, password, token }),
  login: (username: string, password: string) => call<Me>("POST", "/api/login", { username, password }),
  logout: () => call("POST", "/api/logout"),
  me: () => get<Me>("/api/me"),

  users: () => get<User[]>("/api/users"),
  user: (id: string) => get<UserView>(`/api/users/${id}`),
  createUser: (u: { name: string; note?: string; traffic_limit?: number; expires_at?: string }) =>
    call<UserView>("POST", "/api/users", u),
  patchUser: (id: string, p: { note?: string; traffic_limit?: number; expires_at?: string; enabled?: boolean }) =>
    call<UserView>("PATCH", `/api/users/${id}`, p),
  deleteUser: (id: string) => call("DELETE", `/api/users/${id}`),
  resetTraffic: (id: string) => call<UserView>("POST", `/api/users/${id}/reset-traffic`),
  rotateSub: (id: string) => call<UserView>("POST", `/api/users/${id}/rotate-sub`),
  traffic: (id: string, days = 30) => get<TrafficDay[]>(`/api/users/${id}/traffic?days=${days}`),
  awgConfURL: (id: string, awg: string) => `/api/users/${id}/awg/${awg}`,

  xrayCustom: () => get<XrayCustom>("/api/xray/custom"),
  putXrayCustom: (custom: string) => call<ApplyResult<XrayCustom>>("PUT", "/api/xray/custom", { custom }),

  inbounds: () => get<Inbound[]>("/api/inbounds"),
  createInbound: (p: {
    node_id?: string;
    protocol?: "vless" | "vless-tls" | "hysteria2";
    name: string;
    host: string;
    port?: number;
    dest?: string;
    encryption?: boolean;
    obfs?: boolean;
    masquerade?: string;
    acme?: boolean;
    transport?: "tcp" | "ws" | "grpc";
  }) => call<ApplyResult<Inbound>>("POST", "/api/inbounds", p),
  patchInbound: (id: string, enabled: boolean) => call<ApplyResult<Inbound>>("PATCH", `/api/inbounds/${id}`, { enabled }),
  deleteInbound: (id: string) => call<ApplyResult<never>>("DELETE", `/api/inbounds/${id}`),

  awg: () => get<AWG[]>("/api/awg"),
  createAWG: (p: { node_id?: string; name?: string; host: string; port?: number; subnet?: string; dns?: string; plain?: boolean }) =>
    call<AWG>("POST", "/api/awg", p),
  patchAWG: (id: string, enabled: boolean) => call<AWG>("PATCH", `/api/awg/${id}`, { enabled }),
  deleteAWG: (id: string) => call("DELETE", `/api/awg/${id}`),

  nodes: () => get<Node[]>("/api/nodes"),
  createNode: (p: { name: string; address: string; agent_port?: number }) => call<NodeWithInstall>("POST", "/api/nodes", p),
  patchNode: (id: string, p: { name?: string; address?: string; agent_port?: number }) => call<Node>("PATCH", `/api/nodes/${id}`, p),
  deleteNode: (id: string) => call("DELETE", `/api/nodes/${id}`),
  nodeInstall: (id: string) => get<NodeWithInstall>(`/api/nodes/${id}/install`),
  rekeyNode: (id: string) => call<NodeWithInstall>("POST", `/api/nodes/${id}/rekey`),
  syncNode: (id: string) => call<Node>("POST", `/api/nodes/${id}/sync`),
  nodeLogs: (id: string) => get<{ lines: string[] }>(`/api/nodes/${id}/logs`),

  settings: () => get<Settings>("/api/settings"),
  putSettings: (s: { sub_url: string }) => call<Settings>("PUT", "/api/settings", s),
};
