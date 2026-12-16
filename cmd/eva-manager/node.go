package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"

	"github.com/lyovkindanil/Eva_Manager/internal/config"
	"github.com/lyovkindanil/Eva_Manager/internal/node"
	"github.com/lyovkindanil/Eva_Manager/internal/panel"
	"github.com/lyovkindanil/Eva_Manager/internal/server"
	"github.com/lyovkindanil/Eva_Manager/internal/store"
)

// nodeCmd — серверы с агентами: add | list | install | del. Подключения
// на сервере создаются в веб-интерфейсе (или inbound/awg add --node).
func nodeCmd(ctx context.Context, cfg *config.Config, args []string) error {
	if len(args) == 0 {
		return errors.New("нужна подкоманда: add | list | install | del\n" + usage)
	}
	st, _, closeDB, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer closeDB()
	_, pin, err := panel.LoadIdentity(ctx, st)
	if err != nil {
		return err
	}
	srv := &server.Server{PanelPin: pin}
	printInstall := func(n store.Node) error {
		inst, err := srv.Install(n)
		if err != nil {
			return err
		}
		fmt.Printf("Поставьте агента на сервер %s (порт %d/tcp должен быть открыт для панели):\n\n  %s\n\nИли в Docker:\n\n  %s\n",
			n.Address, inst.Port, inst.Script, inst.Docker)
		return nil
	}
	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("node add", flag.ContinueOnError)
		name := fs.String("name", "", "название сервера, например NL")
		addr := fs.String("address", "", "IP или домен сервера")
		port := fs.Int("port", node.DefaultPort, "порт агента")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		k, err := node.NewKey(pin)
		if err != nil {
			return err
		}
		n := store.Node{Name: *name, Address: *addr, AgentPort: *port, AgentKey: hex.EncodeToString(k.Seed[:])}
		if err := st.CreateNode(ctx, &n); err != nil {
			return err
		}
		fmt.Printf("Сервер %q добавлен.\n", n.Name)
		return printInstall(n)
	case "list":
		nodes, err := st.Nodes(ctx)
		if err != nil {
			return err
		}
		for _, n := range nodes {
			where := "сервер панели"
			if !n.IsLocal {
				where = fmt.Sprintf("агент %s:%d", n.Address, n.AgentPort)
			}
			fmt.Printf("%-20s %s, трафик %s\n", n.Name, where, humanBytes(n.TrafficUsed))
		}
		return nil
	case "install", "del":
		fs := flag.NewFlagSet("node "+args[0], flag.ContinueOnError)
		name := fs.String("name", "", "название сервера")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		n, err := nodeByName(ctx, st, *name)
		if err != nil {
			return err
		}
		if n.IsLocal {
			return errors.New("это сервер панели: агент ему не нужен")
		}
		if args[0] == "install" {
			return printInstall(*n)
		}
		if err := st.DeleteNode(ctx, n.ID); err != nil {
			return err
		}
		fmt.Printf("Сервер %q удалён с его подключениями. Агента на нём остановите: systemctl disable --now eva-manager\n", n.Name)
		return nil
	}
	return fmt.Errorf("неизвестная подкоманда node %s", args[0])
}

// nodeByName — сервер по названию или id; пустое — сервер панели.
func nodeByName(ctx context.Context, st *store.Store, name string) (*store.Node, error) {
	if name == "" {
		return st.EnsureLocalNode(ctx)
	}
	nodes, err := st.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		if n.Name == name || n.ID == name {
			return &n, nil
		}
	}
	return nil, fmt.Errorf("нет сервера %q (eva-manager node list)", name)
}
