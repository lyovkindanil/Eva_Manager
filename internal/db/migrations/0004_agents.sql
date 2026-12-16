-- Несколько серверов (этап 4). Сервер, кроме локального, — агент
-- `eva-manager agent`: agent_key — его ключ Ed25519 (seed в hex; панель
-- закрепляет его открытый ключ и может снова показать команду установки),
-- agent_port — порт агента. traffic_ack — последняя записанная порция
-- трафика агента: она записывается в одной транзакции с трафиком, поэтому
-- повтор порции после сбоя не удваивает счётчики. traffic_used — весь
-- трафик сервера, байты.
ALTER TABLE nodes ADD COLUMN agent_port INTEGER NOT NULL DEFAULT 0;
ALTER TABLE nodes ADD COLUMN traffic_ack TEXT NOT NULL DEFAULT '';
ALTER TABLE nodes ADD COLUMN traffic_used BIGINT NOT NULL DEFAULT 0;
