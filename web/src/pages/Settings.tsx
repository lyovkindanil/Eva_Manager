import { useEffect, useState } from "react";
import { api, type Me } from "../api";
import { ErrorBanner, Field, useAction, useAsync } from "../ui";

export function SettingsPage({ me, onLogout }: { me: Me; onLogout: () => void }) {
  const s = useAsync(api.settings, []);
  const [sub, setSub] = useState("");
  const [saved, setSaved] = useState(false);
  const a = useAction();
  useEffect(() => {
    if (s.data) setSub(s.data.sub_url);
  }, [s.data]);
  return (
    <>
      <h1>Настройки</h1>
      <ErrorBanner error={s.error || a.error} />
      <h2>Подписки</h2>
      <form
        className="card form"
        onSubmit={(e) => {
          e.preventDefault();
          a.run(async () => {
            s.setData(await api.putSettings({ sub_url: sub.trim() }));
            setSaved(true);
            setTimeout(() => setSaved(false), 2000);
          });
        }}
      >
        <Field
          label="Внешний адрес подписок"
          hint={
            s.data?.sub_url_from_env
              ? "Задан в EVA_SUB_URL на сервере."
              : "Например, https://vpn.example.com:2096. Пусто — адрес, по которому открыта панель."
          }
        >
          <input value={sub} disabled={s.data?.sub_url_from_env} onChange={(e) => setSub(e.target.value)} placeholder="https://vpn.example.com:2096" />
        </Field>
        {!s.data?.sub_url_from_env && (
          <button className="primary self-start" disabled={a.busy}>
            {saved ? "Сохранено" : "Сохранить"}
          </button>
        )}
      </form>

      <XrayCustomCard />

      <h2>Администратор</h2>
      <div className="card">
        <p>
          {me.via === "session" ? (
            <>
              Вы вошли как <b>{me.username}</b>.
            </>
          ) : (
            "Вход по токену."
          )}
        </p>
        <p className="muted">
          Сменить пароль: на сервере <code>eva-manager admin passwd --name {me.username || "admin"}</code> — все сессии
          закроются.
        </p>
        <button className="ghost self-start" onClick={onLogout}>
          Выйти
        </button>
      </div>
    </>
  );
}

const CUSTOM_EXAMPLE = `{
  "outbounds": [
    { "tag": "warp", "protocol": "wireguard", "settings": { "...": "..." } }
  ],
  "routing": {
    "rules": [{ "type": "field", "domain": ["geosite:openai"], "outboundTag": "warp" }]
  }
}`;

// Дополнительный конфиг Xray: свои выходы, маршрутизация, DNS. Инбаунды
// строит панель — из той же модели, что и ссылки.
function XrayCustomCard() {
  const x = useAsync(api.xrayCustom, []);
  const [text, setText] = useState("");
  const [notice, setNotice] = useState<string | null>(null);
  const a = useAction();
  useEffect(() => {
    if (x.data) setText(x.data.custom);
  }, [x.data]);
  return (
    <>
      <h2>Конфиг Xray для опытных</h2>
      <form
        className="card form"
        onSubmit={(e) => {
          e.preventDefault();
          setNotice(null);
          a.run(async () => {
            const r = await api.putXrayCustom(text);
            if (r.item) x.setData(r.item);
            setNotice(r.error ? `Сохранено, но применилось не везде: ${r.error}` : "Проверено и применено на всех серверах.");
          });
        }}
      >
        <ErrorBanner error={x.error || a.error} />
        {notice && <div className="banner">{notice}</div>}
        <p className="muted">
          Дополнение к конфигу Xray всех серверов: свои выходы (например, WARP), правила маршрутизации, DNS. Подключения
          задаются в разделе «Подключения» — из них же строятся ссылки, поэтому здесь их нет. Частные сети остаются
          закрытыми: правила панели идут первыми. Перед сохранением конфиг проверяется <code>xray run -test</code>.
        </p>
        {x.data && <p className="muted small-text">Можно: {x.data.help}.</p>}
        <textarea
          className="code-input"
          spellCheck={false}
          rows={12}
          value={text}
          placeholder={CUSTOM_EXAMPLE}
          onChange={(e) => setText(e.target.value)}
        />
        <button className="primary self-start" disabled={a.busy}>
          {a.busy ? "Проверка и применение…" : "Проверить и применить"}
        </button>
        {x.data?.config && (
          <details>
            <summary>Итоговый конфиг сервера панели (без закрытых ключей)</summary>
            <pre className="code-view">{x.data.config}</pre>
          </details>
        )}
      </form>
    </>
  );
}
