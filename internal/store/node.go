package store

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/lyovkindanil/Eva_Manager/internal/db"
	"github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// NodeByID — сервер по id.
func (s *Store) NodeByID(ctx context.Context, id string) (*Node, error) {
	return scanNode(s.db.QueryRow(ctx, `SELECT `+nodeCols+` FROM nodes WHERE id = ?`, id))
}

func validNode(name, address string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("нужно название сервера")
	}
	bad := address == "" || strings.ContainsAny(address, " /@?#[]")
	if strings.Contains(address, ":") && net.ParseIP(address) == nil {
		bad = true // порт отдельно, IPv6 — без скобок
	}
	if bad {
		return fmt.Errorf("адрес сервера %q: ожидался IP или домен без порта", address)
	}
	return nil
}

// CreateNode сохраняет сервер с агентом. ID и время создания задаются
// здесь.
func (s *Store) CreateNode(ctx context.Context, n *Node) error {
	if err := validNode(n.Name, n.Address); err != nil {
		return err
	}
	n.ID = NewID()
	n.IsLocal = false
	n.CreatedAt = s.now().Truncate(time.Second)
	_, err := s.db.Exec(ctx, `INSERT INTO nodes (`+nodeCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.ID, n.Name, n.Address, false, n.AgentKey, n.AgentPort, "", 0, n.CreatedAt.Unix())
	return err
}

// UpdateNode меняет название, адрес и порт агента. Подключения, у
// которых в ссылках был прежний адрес сервера, получают новый — в той же
// транзакции.
func (s *Store) UpdateNode(ctx context.Context, id, name, address string, port int) error {
	if address == "" {
		if strings.TrimSpace(name) == "" {
			return errors.New("нужно название сервера")
		}
	} else if err := validNode(name, address); err != nil {
		return err
	}
	return s.db.InTx(ctx, func(tx *db.Tx) error {
		var old string
		if err := tx.QueryRow(ctx, `SELECT address FROM nodes WHERE id = ?`, id).Scan(&old); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE nodes SET name = ?, address = ?, agent_port = ? WHERE id = ?`,
			name, address, port, id); err != nil {
			return err
		}
		if old == "" || old == address || address == "" {
			return nil
		}
		for _, t := range []string{"inbounds", "awg_interfaces"} {
			if _, err := tx.Exec(ctx, `UPDATE `+t+` SET link_host = ? WHERE node_id = ? AND link_host = ?`, address, id, old); err != nil {
				return err
			}
		}
		return nil
	})
}

// SetNodeAgentKey — новый ключ агента (переустановка).
func (s *Store) SetNodeAgentKey(ctx context.Context, id, key string) error {
	_, err := s.db.Exec(ctx, `UPDATE nodes SET agent_key = ?, traffic_ack = '' WHERE id = ? AND NOT is_local`, key, id)
	return err
}

// DeleteNode удаляет сервер с агентом вместе с его подключениями;
// локальный сервер не удаляется.
func (s *Store) DeleteNode(ctx context.Context, id string) error {
	n, err := s.NodeByID(ctx, id)
	if err != nil {
		return err
	}
	if n.IsLocal {
		return errors.New("сервер панели не удаляется")
	}
	_, err = s.db.Exec(ctx, `DELETE FROM nodes WHERE id = ?`, id)
	return err
}

// AddTraffic записывает трафик пользователей с сервера nodeID за сутки
// day одной транзакцией: счётчики пользователей, суточные записи и
// трафик сервера. ack — порция агента: записывается вместе с трафиком,
// и порция, которая уже записана, второй раз не учитывается (пустой ack
// — без этой проверки, для локального сервера). Удалённые пользователи
// пропускаются.
func (s *Store) AddTraffic(ctx context.Context, nodeID, ack, day string, traffic map[string]xray.Traffic) error {
	total := int64(0)
	for _, t := range traffic {
		total += t.Uplink + t.Downlink
	}
	if total == 0 && ack == "" {
		return nil
	}
	return s.db.InTx(ctx, func(tx *db.Tx) error {
		if ack != "" {
			var last string
			if err := tx.QueryRow(ctx, `SELECT traffic_ack FROM nodes WHERE id = ?`, nodeID).Scan(&last); err != nil {
				return err
			}
			if last == ack {
				return nil
			}
			if _, err := tx.Exec(ctx, `UPDATE nodes SET traffic_ack = ? WHERE id = ?`, ack, nodeID); err != nil {
				return err
			}
		}
		for id, t := range traffic {
			if t.Uplink == 0 && t.Downlink == 0 {
				continue
			}
			res, err := tx.Exec(ctx, `UPDATE users SET traffic_used = traffic_used + ? WHERE id = ?`, t.Uplink+t.Downlink, id)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err == nil && n == 0 {
				continue // пользователя удалили
			}
			if err := addDaily(ctx, tx, id, day, t.Uplink, t.Downlink); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE nodes SET traffic_used = traffic_used + ? WHERE id = ?`, total, nodeID)
		return err
	})
}
