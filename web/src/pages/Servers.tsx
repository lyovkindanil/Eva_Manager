import { useEffect, useState } from "react";
import { api, type Install, type Node } from "../api";
import { bytes, duration } from "../format";
import { Copy, ErrorBanner, Field, Modal, useAction, useAsync } from "../ui";

// Серверы: этот (панель управляет его ядрами сама) и серверы с агентом.
export function Servers() {
  const nodes = useAsync(api.nodes, []);
  const [adding, setAdding] = useState(false);
  const [editing, setEditing] = useState<Node | null>(null);
  const [install, setInstall] = useState<{ node: Node; install: Install; fresh: boolean } | null>(null);
  const act = useAction();

  // Состояние агентов обновляется раз в 30 секунд — подтягиваем.
  useEffect(() => {
    const id = setInterval(() => nodes.reload(), 10000);
    return () => clearInterval(id);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  return (
    <>
      <div className="page-head">
        <h1>Серверы</h1>
        <div className="actions">
          <button className="primary" onClick={() => setAdding(true)}>
            + Добавить сервер
          </button>
        </div>
      </div>
      <ErrorBanner error={nodes.error || act.error} />
      <p className="muted">
        Каждый сервер — свой Xray и AmneziaWG. На сервер ставится агент (одна команда), дальше всё настраивается здесь:
        подключения на вкладке «Подключения», пользователи получают доступ ко всем серверам сразу, в подписке — ссылки на
        каждый.
      </p>
      {nodes.data && (
        <div className="servers">
          {nodes.data.map((n) => (
            <ServerCard
              key={n.id}
              n={n}
              busy={act.busy}
              onEdit={() => setEditing(n)}
              onInstall={() =>
                act.run(async () => {
                  const r = await api.nodeInstall(n.id);
                  setInstall({ node: r, install: r.install, fresh: false });
                })
              }
              onSync={() =>
                act.run(async () => {
                  await api.syncNode(n.id);
                  nodes.reload();
                })
              }
              onRekey={() =>
                confirm(`Выдать серверу ${n.name} новый ключ? Агент с прежним ключом перестанет приниматься — его нужно будет переустановить.`) &&
                act.run(async () => {
                  const r = await api.rekeyNode(n.id);
                  setInstall({ node: r, install: r.install, fresh: true });
                  nodes.reload();
                })
              }
              onDelete={() =>
                confirm(
                  `Удалить сервер ${n.name}? Его подключения (${n.inbounds + n.awg_count}) удалятся, ссылки пользователей на него перестанут работать. Агент на сервере останется — остановите его там.`,
                ) &&
                act.run(async () => {
                  await api.deleteNode(n.id);
                  nodes.reload();
                })
              }
            />
          ))}
        </div>
      )}
      {adding && (
        <AddServer
          onClose={() => setAdding(false)}
          onDone={(r) => {
            setAdding(false);
            setInstall({ node: r, install: r.install, fresh: true });
            nodes.reload();
          }}
        />
      )}
      {editing && (
        <EditServer
          n={editing}
          onClose={() => setEditing(null)}
          onDone={() => {
            setEditing(null);
            nodes.reload();
          }}
        />
      )}
      {install && <InstallModal {...install} onClose={() => setInstall(null)} />}
    </>
  );
}

function ago(t?: string) {
  if (!t) return "";
  const s = (Date.now() - new Date(t).getTime()) / 1000;
  return s < 5 ? "только что" : `${duration(s)} назад`;
}

function ServerCard({
  n,
  busy,
  onEdit,
  onInstall,
  onSync,
  onRekey,
  onDelete,
}: {
  n: Node;
  busy: boolean;
  onEdit: () => void;
  onInstall: () => void;
  onSync: () => void;
  onRekey: () => void;
  onDelete: () => void;
}) {
  const x = n.xray;
  const xrayOK = x && x.running && !x.problem;
  const ok = n.online && !n.apply_error && !n.sync_error && (!x || xrayOK || !x.installed);
  const state = n.is_local ? "Сервер панели" : n.online ? "В сети" : n.last_seen ? "Нет связи" : "Ждёт агента";
  const [logs, setLogs] = useState(false);
  return (
    <div className={`card server ${ok ? "" : "warn"}`}>
      <div className="card-head">
        <span className="server-title">
          <span className={`dot ${n.online ? "on" : "off"}`} /> {n.name}
        </span>
        <span className={`pill ${n.online ? "on" : "off"}`}>{state}</span>
      </div>
      <span className="muted">
        {n.address || (n.is_local ? "адрес не задан — укажите, чтобы ссылки строились по нему" : "")}
        {!n.is_local && ` · агент :${n.agent_port}`}
        {n.agent_version && ` · ${n.agent_version}`}
      </span>
      <div className="server-facts">
        <span>
          <span className="label">Xray</span> {x ? (x.installed ? (x.running ? "работает" : "остановлен") : "не установлен") : "—"}
          {x?.version && <span className="muted"> {x.version}</span>}
        </span>
        <span>
          <span className="label">Подключения</span> {n.inbounds} VLESS · {n.awg_count} AWG
        </span>
        <span>
          <span className="label">Трафик</span> {bytes(n.traffic_used)}
        </span>
        {!n.is_local && n.last_seen && (
          <span>
            <span className="label">Связь</span> {ago(n.last_seen)}
          </span>
        )}
      </div>
      {n.error && <span className="problem">{n.error}</span>}
      {n.apply_error && <span className="problem">Конфиг не применён, работает прежний: {n.apply_error}</span>}
      {n.sync_error && <span className="problem">{n.sync_error}</span>}
      {x?.problem && <span className="problem">{x.problem}</span>}
      {n.awg
        .filter((a) => a.problem)
        .map((a) => (
          <span key={a.id} className="problem">
            AmneziaWG {a.name}: {a.problem}
          </span>
        ))}
      <div className="server-actions">
        <button className="ghost small" disabled={busy} onClick={onEdit}>
          Изменить
        </button>
        {!n.is_local && (
          <>
            <button className="ghost small" disabled={busy} onClick={onInstall}>
              Команда установки
            </button>
            <button className="ghost small" disabled={busy} onClick={onSync}>
              Проверить связь
            </button>
          </>
        )}
        <button className="ghost small" onClick={() => setLogs(!logs)}>
          {logs ? "Скрыть журнал" : "Журнал Xray"}
        </button>
        {!n.is_local && (
          <>
            <button className="ghost small" disabled={busy} onClick={onRekey}>
              Новый ключ
            </button>
            <button className="ghost small danger-text" disabled={busy} onClick={onDelete}>
              Удалить
            </button>
          </>
        )}
      </div>
      {logs && <NodeLogs id={n.id} />}
    </div>
  );
}

function NodeLogs({ id }: { id: string }) {
  const [lines, setLines] = useState<string[]>([]);
  const [err, setErr] = useState("");
  useEffect(() => {
    let alive = true;
    const load = () =>
      api
        .nodeLogs(id)
        .then((r) => alive && (setLines(r.lines), setErr("")))
        .catch((e: Error) => alive && setErr(e.message));
    load();
    const t = setInterval(load, 3000);
    return () => {
      alive = false;
      clearInterval(t);
    };
  }, [id]);
  if (err) return <span className="problem">{err}</span>;
  return <pre className="logs">{lines.length ? lines.join("\n") : "Журнал пуст"}</pre>;
}

function AddServer({ onClose, onDone }: { onClose: () => void; onDone: (r: Node & { install: Install }) => void }) {
  const [name, setName] = useState("");
  const [address, setAddress] = useState("");
  const [port, setPort] = useState("");
  const a = useAction();
  return (
    <Modal title="Новый сервер" onClose={onClose}>
      <form
        className="form"
        onSubmit={(e) => {
          e.preventDefault();
          a.run(async () => onDone(await api.createNode({ name: name.trim(), address: address.trim(), agent_port: port ? Number(port) : 0 })));
        }}
      >
        <ErrorBanner error={a.error} />
        <Field label="Название" hint="Например, Нидерланды — видно в панели">
          <input autoFocus required value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field label="Адрес сервера" hint="IP или домен: по нему панель обращается к агенту, он же — в ссылках клиентов">
          <input required value={address} onChange={(e) => setAddress(e.target.value)} placeholder="203.0.113.10" />
        </Field>
        <Field label="Порт агента (TCP)" hint="Пусто — 7443. Откройте его в файрволе сервера для адреса панели">
          <input inputMode="numeric" value={port} onChange={(e) => setPort(e.target.value)} placeholder="7443" />
        </Field>
        <button className="primary" disabled={a.busy}>
          Добавить и получить команду установки
        </button>
      </form>
    </Modal>
  );
}

function EditServer({ n, onClose, onDone }: { n: Node; onClose: () => void; onDone: () => void }) {
  const [name, setName] = useState(n.name);
  const [address, setAddress] = useState(n.address);
  const [port, setPort] = useState(n.agent_port ? String(n.agent_port) : "");
  const a = useAction();
  return (
    <Modal title={n.name} onClose={onClose}>
      <form
        className="form"
        onSubmit={(e) => {
          e.preventDefault();
          a.run(async () => {
            await api.patchNode(n.id, { name: name.trim(), address: address.trim(), ...(n.is_local ? {} : { agent_port: port ? Number(port) : 0 }) });
            onDone();
          });
        }}
      >
        <ErrorBanner error={a.error} />
        <Field label="Название">
          <input autoFocus required value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field
          label="Адрес сервера"
          hint={n.is_local ? "По умолчанию для новых подключений этого сервера" : "Подключения с прежним адресом в ссылках получат новый"}
        >
          <input required={!n.is_local} value={address} onChange={(e) => setAddress(e.target.value)} />
        </Field>
        {!n.is_local && (
          <Field label="Порт агента (TCP)" hint="Если меняете — поменяйте и EVA_AGENT_LISTEN на сервере">
            <input inputMode="numeric" value={port} onChange={(e) => setPort(e.target.value)} placeholder="7443" />
          </Field>
        )}
        <button className="primary" disabled={a.busy}>
          Сохранить
        </button>
      </form>
    </Modal>
  );
}

function InstallModal({ node, install, fresh, onClose }: { node: Node; install: Install; fresh: boolean; onClose: () => void }) {
  return (
    <Modal title={`Агент на сервер ${node.name}`} onClose={onClose}>
      <div className="form">
        {fresh && <p>Сервер добавлен. Поставьте на него агента — одна команда от root:</p>}
        <span className="label">Linux с systemd</span>
        <code className="link">{install.script}</code>
        <div>
          <Copy text={install.script} />
        </div>
        <span className="label">Или Docker</span>
        <code className="link">{install.docker}</code>
        <div>
          <Copy text={install.docker} />
        </div>
        <p className="muted">
          Откройте порт {install.port}/tcp для адреса панели. Агент подключится сам, сервер станет «В сети» в течение 30
          секунд. Ключ в команде — пропуск к серверу: не публикуйте его; если он утёк — «Новый ключ».
        </p>
      </div>
    </Modal>
  );
}
