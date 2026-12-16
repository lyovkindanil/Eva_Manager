import { useState } from "react";
import { api, type AWG, type Inbound, type Node } from "../api";
import { ErrorBanner, Field, Modal, useAction, useAsync } from "../ui";

// Подключения всех серверов: инбаунды Xray (VLESS Reality и Hysteria2) и
// интерфейсы AmneziaWG. С несколькими серверами у каждого видно, на каком он.
export function Connections() {
  const inbounds = useAsync(api.inbounds, []);
  const awgs = useAsync(api.awg, []);
  const nodes = useAsync(api.nodes, []);
  const nodeList = nodes.data ?? [];
  const nodeName = (id: string) => (nodeList.length > 1 ? nodeList.find((n) => n.id === id)?.name : undefined);
  const [adding, setAdding] = useState<"vless" | "hysteria2" | "awg" | "wireguard" | null>(null);
  const act = useAction();
  const [notice, setNotice] = useState<string | null>(null);

  const applied = (r: { applied: boolean; error?: string }) => {
    setNotice(
      r.error
        ? `Сохранено, но применилось не везде: ${r.error}`
        : r.applied
          ? null
          : "Сохранено. Xray не найден — применится при его запуске.",
    );
  };

  return (
    <>
      <div className="page-head">
        <h1>Подключения</h1>
        <div className="actions">
          <button className="primary" onClick={() => setAdding("vless")}>
            + VLESS Reality
          </button>
          <button className="primary" onClick={() => setAdding("hysteria2")}>
            + Hysteria2
          </button>
          <button className="primary" onClick={() => setAdding("awg")}>
            + AmneziaWG
          </button>
          <button className="primary" onClick={() => setAdding("wireguard")}>
            + WireGuard
          </button>
        </div>
      </div>
      <ErrorBanner error={inbounds.error || awgs.error || nodes.error || act.error} />
      {notice && <div className="banner warn">{notice}</div>}
      <p className="muted">
        Каждый пользователь получает доступ ко всем включённым подключениям на всех серверах. Не забудьте открыть порты на
        сервере: VLESS — TCP, Hysteria2, AmneziaWG и WireGuard — UDP.
      </p>

      {(
        [
          ["vless", "VLESS Reality"],
          ["hysteria2", "Hysteria2"],
        ] as const
      ).map(([proto, title]) => {
        const list = inbounds.data?.filter((i) => i.protocol === proto);
        return (
          <section key={proto}>
            <h2>{title}</h2>
            {list?.length === 0 && <div className="card empty muted">Нет инбаундов.</div>}
            {list && list.length > 0 && (
              <div className="card list">
                {list.map((i) => (
                  <InboundRow
                    key={i.id}
                    i={i}
                    node={nodeName(i.node_id)}
                    busy={act.busy}
                    onToggle={() =>
                      act.run(async () => {
                        applied(await api.patchInbound(i.id, !i.enabled));
                        inbounds.reload();
                      })
                    }
                    onDelete={() =>
                      confirm(`Удалить инбаунд ${i.name}? Ссылки пользователей на него перестанут работать.`) &&
                      act.run(async () => {
                        applied(await api.deleteInbound(i.id));
                        inbounds.reload();
                      })
                    }
                  />
                ))}
              </div>
            )}
          </section>
        );
      })}

      <h2>AmneziaWG и WireGuard</h2>
      {awgs.data?.length === 0 && <div className="card empty muted">Нет интерфейсов.</div>}
      {awgs.data && awgs.data.length > 0 && (
        <div className="card list">
          {awgs.data.map((a) => (
            <AWGRow
              key={a.id}
              a={a}
              node={nodeName(a.node_id)}
              busy={act.busy}
              onToggle={() =>
                act.run(async () => {
                  await api.patchAWG(a.id, !a.enabled);
                  awgs.reload();
                })
              }
              onDelete={() =>
                confirm(`Удалить ${a.name}? Ключи пользователей на нём перестанут работать.`) &&
                act.run(async () => {
                  await api.deleteAWG(a.id);
                  awgs.reload();
                })
              }
            />
          ))}
        </div>
      )}
      {adding === "vless" && (
        <AddInbound
          nodes={nodeList}
          onClose={() => setAdding(null)}
          onDone={(r) => {
            applied(r);
            setAdding(null);
            inbounds.reload();
          }}
        />
      )}
      {adding === "hysteria2" && (
        <AddHysteria
          nodes={nodeList}
          onClose={() => setAdding(null)}
          onDone={(r) => {
            applied(r);
            setAdding(null);
            inbounds.reload();
          }}
        />
      )}
      {(adding === "awg" || adding === "wireguard") && (
        <AddAWG
          plain={adding === "wireguard"}
          nodes={nodeList}
          onClose={() => setAdding(null)}
          onDone={() => {
            setAdding(null);
            awgs.reload();
          }}
        />
      )}
    </>
  );
}

function InboundRow({ i, node, busy, onToggle, onDelete }: { i: Inbound; node?: string; busy: boolean; onToggle: () => void; onDelete: () => void }) {
  return (
    <div className="row">
      <span className={`dot ${i.enabled ? "on" : "off"}`} />
      <span className="grow">
        <span className="row-title">{i.name}</span> {node && <span className="node-tag">{node}</span>}
        {i.protocol === "hysteria2" ? (
          <span className="muted">
            {" "}
            · {i.host}:{i.port}/udp
            {i.obfs ? " · salamander" : ""}
            {i.masquerade ? ` · маскировка ${i.masquerade}` : ""}
            {i.key_sha256 && (
              <span
                className="block"
                title="Самоподписанный сертификат: VPN4Eva запомнит этот ключ при первом подключении, другие клиенты проверяют pinSHA256 из ссылки"
              >
                ключ сертификата <code>{i.key_sha256}</code>
              </span>
            )}
          </span>
        ) : (
          <span className="muted">
            {" "}
            · {i.host}:{i.port} · маскировка {i.dest}
            {i.encryption && " · VLESS Encryption"}
          </span>
        )}
      </span>
      <button className="ghost small" disabled={busy} onClick={onToggle}>
        {i.enabled ? "Выключить" : "Включить"}
      </button>
      <button className="ghost small danger-text" disabled={busy} onClick={onDelete}>
        Удалить
      </button>
    </div>
  );
}

function AWGRow({ a, node, busy, onToggle, onDelete }: { a: AWG; node?: string; busy: boolean; onToggle: () => void; onDelete: () => void }) {
  const state = !a.enabled ? "выключен" : a.running ? "работает" : "запускается";
  return (
    <div className="row wrap">
      <span className={`dot ${a.enabled && a.running ? "on" : "off"}`} />
      <span className="grow">
        <span className="row-title">{a.name}</span> {node && <span className="node-tag">{node}</span>}
        <span className="muted">
          {" "}
          · {a.plain ? "WireGuard · " : ""}
          {a.host}:{a.port}/udp · {a.iface} · {a.subnet} · {state}
        </span>
        {a.problem && <span className="problem block">{a.problem}</span>}
      </span>
      <button className="ghost small" disabled={busy} onClick={onToggle}>
        {a.enabled ? "Выключить" : "Включить"}
      </button>
      <button className="ghost small danger-text" disabled={busy} onClick={onDelete}>
        Удалить
      </button>
    </div>
  );
}

// Адрес сервера по умолчанию: заданный у сервера, а у сервера панели без
// адреса — тот, по которому открыта панель (если это не 127.0.0.1 через
// SSH-туннель).
function defaultHost(n?: Node) {
  if (n?.address) return n.address;
  if (n && !n.is_local) return "";
  const h = window.location.hostname;
  return h === "localhost" || h === "127.0.0.1" || h === "::1" ? "" : h;
}

// Выбор сервера: только если их несколько.
function ServerSelect({ nodes, value, onChange }: { nodes: Node[]; value: string; onChange: (id: string) => void }) {
  if (nodes.length < 2) return null;
  return (
    <Field label="Сервер">
      <select value={value} onChange={(e) => onChange(e.target.value)}>
        {nodes.map((n) => (
          <option key={n.id} value={n.id}>
            {n.name}
            {n.address ? ` (${n.address})` : ""}
            {!n.is_local && !n.online ? " — нет связи" : ""}
          </option>
        ))}
      </select>
    </Field>
  );
}

// useServer — выбранный сервер и адрес для ссылок: при смене сервера адрес
// меняется на его адрес, если его не правили руками.
function useServer(nodes: Node[]) {
  const [nodeID, setNodeID] = useState(nodes[0]?.id ?? "");
  const node = nodes.find((n) => n.id === nodeID) ?? nodes[0];
  const [host, setHost] = useState(defaultHost(node));
  const [touched, setTouched] = useState(false);
  const pick = (id: string) => {
    setNodeID(id);
    if (!touched) setHost(defaultHost(nodes.find((n) => n.id === id)));
  };
  return { node, nodeID: node?.id ?? "", pick, host, setHost: (h: string) => (setTouched(true), setHost(h)) };
}

function AddInbound({ nodes, onClose, onDone }: { nodes: Node[]; onClose: () => void; onDone: (r: { applied: boolean; error?: string }) => void }) {
  const [name, setName] = useState("");
  const srv = useServer(nodes);
  const { host, setHost } = srv;
  const [port, setPort] = useState("");
  const [dest, setDest] = useState("");
  const [enc, setEnc] = useState(false);
  const a = useAction();
  return (
    <Modal title="VLESS Reality" onClose={onClose}>
      <form
        className="form"
        onSubmit={(e) => {
          e.preventDefault();
          a.run(async () =>
            onDone(
              await api.createInbound({
                node_id: srv.nodeID,
                name: name.trim(),
                host: host.trim(),
                port: port ? Number(port) : 0,
                dest: dest.trim(),
                encryption: enc,
              }),
            ),
          );
        }}
      >
        <ErrorBanner error={a.error} />
        <ServerSelect nodes={nodes} value={srv.nodeID} onChange={srv.pick} />
        <Field label="Название" hint="Например, NL-1 — видно у клиентов">
          <input autoFocus required value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field label="Адрес сервера" hint="IP или домен, по которому клиенты подключаются">
          <input required value={host} onChange={(e) => setHost(e.target.value)} placeholder="vpn.example.com" />
        </Field>
        <div className="two">
          <Field label="Порт (TCP)" hint="Пусто — 443, а если он занят другой программой, 8443, 2053…">
            <input inputMode="numeric" value={port} onChange={(e) => setPort(e.target.value)} placeholder="443" />
          </Field>
          <Field label="Сайт маскировки" hint="Пусто — из проверенного списка">
            <input value={dest} onChange={(e) => setDest(e.target.value)} placeholder="www.example.com:443" />
          </Field>
        </div>
        <label className="check">
          <input type="checkbox" checked={enc} onChange={(e) => setEnc(e.target.checked)} />
          <span>VLESS Encryption (постквантовое шифрование поверх Reality). Нужен клиент с его поддержкой — VPN4Eva или Xray 25.9+.</span>
        </label>
        <button className="primary" disabled={a.busy}>
          {a.busy
            ? srv.node && !srv.node.is_local
              ? "Отправка на сервер, проверка конфига и перезапуск Xray…"
              : "Проверка конфига и перезапуск Xray…"
            : "Создать"}
        </button>
      </form>
    </Modal>
  );
}

function AddHysteria({ nodes, onClose, onDone }: { nodes: Node[]; onClose: () => void; onDone: (r: { applied: boolean; error?: string }) => void }) {
  const [name, setName] = useState("");
  const srv = useServer(nodes);
  const { host, setHost } = srv;
  const [port, setPort] = useState("");
  const [obfs, setObfs] = useState(false);
  const [masq, setMasq] = useState("");
  const a = useAction();
  return (
    <Modal title="Hysteria2" onClose={onClose}>
      <form
        className="form"
        onSubmit={(e) => {
          e.preventDefault();
          a.run(async () =>
            onDone(
              await api.createInbound({
                protocol: "hysteria2",
                node_id: srv.nodeID,
                name: name.trim(),
                host: host.trim(),
                port: port ? Number(port) : 0,
                obfs,
                masquerade: obfs ? "" : masq.trim(),
              }),
            ),
          );
        }}
      >
        <ErrorBanner error={a.error} />
        <ServerSelect nodes={nodes} value={srv.nodeID} onChange={srv.pick} />
        <p className="muted">
          QUIC поверх UDP — быстрее на плохих каналах. Сертификат панель создаёт сама: клиенты проверяют его по отпечатку (pinSHA256 в ссылке), VPN4Eva
          запоминает его при первом подключении.
        </p>
        <Field label="Название" hint="Например, NL-HY — видно у клиентов">
          <input autoFocus required value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field label="Адрес сервера" hint="IP или домен, по которому клиенты подключаются">
          <input required value={host} onChange={(e) => setHost(e.target.value)} placeholder="vpn.example.com" />
        </Field>
        <div className="two">
          <Field label="Порт (UDP)" hint="Пусто — 443 (UDP, не мешает VLESS на TCP 443), если занят — 8443…">
            <input inputMode="numeric" value={port} onChange={(e) => setPort(e.target.value)} placeholder="443" />
          </Field>
          <Field label="Сайт для сканеров" hint="Пусто — ответ 404. Например, https://www.bing.com/">
            <input value={obfs ? "" : masq} disabled={obfs} onChange={(e) => setMasq(e.target.value)} placeholder="https://www.example.com/" />
          </Field>
        </div>
        <label className="check">
          <input type="checkbox" checked={obfs} onChange={(e) => setObfs(e.target.checked)} />
          <span>
            Маскировка salamander: трафик не похож на QUIC, помогает, если провайдер режет QUIC. Клиенту нужен пароль из ссылки — его понимают VPN4Eva, Hiddify,
            v2rayN и официальный клиент.
          </span>
        </label>
        <button className="primary" disabled={a.busy}>
          {a.busy
            ? srv.node && !srv.node.is_local
              ? "Отправка на сервер, проверка конфига и перезапуск Xray…"
              : "Проверка конфига и перезапуск Xray…"
            : "Создать"}
        </button>
      </form>
    </Modal>
  );
}

function AddAWG({ plain, nodes, onClose, onDone }: { plain: boolean; nodes: Node[]; onClose: () => void; onDone: () => void }) {
  const [name, setName] = useState("");
  const srv = useServer(nodes);
  const { host, setHost } = srv;
  const [port, setPort] = useState("");
  const [subnet, setSubnet] = useState("");
  const a = useAction();
  return (
    <Modal title={plain ? "WireGuard" : "AmneziaWG"} onClose={onClose}>
      <form
        className="form"
        onSubmit={(e) => {
          e.preventDefault();
          a.run(async () => {
            await api.createAWG({ node_id: srv.nodeID, name: name.trim(), host: host.trim(), port: port ? Number(port) : 0, subnet: subnet.trim(), plain });
            onDone();
          });
        }}
      >
        <ErrorBanner error={a.error} />
        <ServerSelect nodes={nodes} value={srv.nodeID} onChange={srv.pick} />
        {plain ? (
          <p className="muted">
            Обычный WireGuard без маскировки — для официального приложения WireGuard и роутеров. Его легко узнаёт DPI: где
            WireGuard блокируют, берите AmneziaWG. Пользователи получат ссылку <code>wireguard://</code> и файл .conf.
          </p>
        ) : (
          <p className="muted">
            Ключи и маскировка AmneziaWG 2.0 создаются автоматически. Пользователи получат ключ <code>vpn://</code> и файл .conf.
          </p>
        )}
        <Field label="Название" hint={plain ? "Пусто — WireGuard" : "Пусто — AmneziaWG"}>
          <input autoFocus value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field label="Адрес сервера">
          <input required value={host} onChange={(e) => setHost(e.target.value)} placeholder="vpn.example.com" />
        </Field>
        <div className="two">
          <Field label="Порт (UDP)" hint="Пусто — 51820 или следующий свободный в системе">
            <input inputMode="numeric" value={port} onChange={(e) => setPort(e.target.value)} />
          </Field>
          <Field label="Подсеть клиентов" hint="Пусто — первая свободная от 10.8.0.0/24 (не пересекается с wg-easy и другими VPN)">
            <input value={subnet} onChange={(e) => setSubnet(e.target.value)} />
          </Field>
        </div>
        <button className="primary" disabled={a.busy}>
          Создать
        </button>
      </form>
    </Modal>
  );
}
