package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/lyovkindanil/Eva_Manager/internal/config"
	"github.com/lyovkindanil/Eva_Manager/internal/inbound"
	"github.com/lyovkindanil/Eva_Manager/internal/store"
	"github.com/lyovkindanil/Eva_Manager/internal/sysnet"
)

// inboundCmd — управление инбаундами: add | list | del. Изменения пишутся
// в базу и применяются к работающему ядру командой `eva-manager apply`
// (с проверкой конфига и откатом).
func inboundCmd(ctx context.Context, cfg *config.Config, args []string) error {
	if len(args) == 0 {
		return errors.New("нужна подкоманда: add | list | del\n" + usage)
	}
	st, node, closeDB, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer closeDB()
	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("inbound add", flag.ContinueOnError)
		name := fs.String("name", "", "имя инбаунда, например NL-1")
		host := fs.String("host", "", "адрес сервера для ссылок (домен или IP)")
		port := fs.Int("port", 0, "порт (по умолчанию 443, если занят — 8443, 2053…)")
		dest := fs.String("dest", "", "сайт маскировки «хост:443» (по умолчанию из проверенного списка)")
		enc := fs.Bool("encryption", false, "включить VLESS Encryption (mlkem768x25519plus, native/0rtt/600s)")
		on := fs.String("node", "", "сервер (eva-manager node list); по умолчанию сервер панели")
		proto := fs.String("protocol", inbound.ProtocolVLESS, "протокол: vless (Reality) или hysteria2")
		obfs := fs.Bool("obfs", false, "hysteria2: маскировка salamander (не похоже на QUIC)")
		masq := fs.String("masquerade", "", "hysteria2: сайт для сканеров, например https://www.bing.com/")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		node, err := nodeByName(ctx, st, *on)
		if err != nil {
			return err
		}
		if *host == "" {
			*host = node.Address
		}
		if *name == "" || *host == "" {
			return errors.New("нужны --name и --host")
		}
		existing, err := st.Inbounds(ctx, node.ID)
		if err != nil {
			return err
		}
		network := inbound.Inbound{Protocol: *proto}.Network()
		busy := sysnet.TCPBusy
		if network == "udp" {
			awgs, err := st.AWGInterfaces(ctx, node.ID)
			if err != nil {
				return err
			}
			busy = func(p int) bool {
				for _, a := range awgs {
					if a.Port == p {
						return true
					}
				}
				return node.IsLocal && sysnet.UDPBusy(p)
			}
		} else if !node.IsLocal { // занятое на другом сервере отсюда не видно
			busy = func(int) bool { return false }
		}
		if *port == 0 {
			*port = inbound.NextPort(existing, network, busy)
		} else {
			for _, e := range existing {
				if e.Port == *port && e.Network() == network {
					return fmt.Errorf("порт %d уже у инбаунда %q", *port, e.Name)
				}
			}
			if busy(*port) {
				return fmt.Errorf("%s-порт %d занят (другой программой или AmneziaWG): укажите другой --port или не указывайте его", strings.ToUpper(network), *port)
			}
		}
		var in inbound.Inbound
		switch *proto {
		case inbound.ProtocolVLESS:
			in, err = inbound.NewVLESSReality(store.NewID(), node.ID, *name, *port, *host, *dest)
			if err == nil && *enc {
				err = in.EnableEncryption("native", "0rtt", 600, "")
			}
		case inbound.ProtocolHysteria2:
			in, err = inbound.NewHysteria2(store.NewID(), node.ID, *name, *port, *host, *obfs, *masq)
		default:
			err = fmt.Errorf("протокол %q не поддерживается (vless или hysteria2)", *proto)
		}
		if err != nil {
			return err
		}
		if err := st.CreateInbound(ctx, in); err != nil {
			return err
		}
		if h := in.Hysteria; h != nil {
			pin, _ := h.PinSHA256()
			fmt.Printf("Инбаунд Hysteria2 %q создан: %s:%d/udp, %s\n", in.Name, in.LinkHost, in.Port, encState(in))
			fmt.Printf("  pinSHA256 %s\n", pin)
		} else {
			pbk, _ := in.Reality.PublicKey()
			fmt.Printf("Инбаунд %q создан: %s:%d, маскировка %s\n", in.Name, in.LinkHost, in.Port, in.Reality.Dest)
			fmt.Printf("  pbk %s\n  sid %s\n  encryption: %s\n", pbk, in.Reality.ShortIDs[0], encState(in))
		}
		fmt.Println("Примените к работающему ядру: eva-manager apply")
		return nil
	case "list":
		list, err := st.Inbounds(ctx, node.ID)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Println("Инбаундов нет: eva-manager inbound add --name NL-1 --host vpn.example.com")
			return nil
		}
		for _, in := range list {
			state := "вкл"
			if !in.Enabled {
				state = "ВЫКЛ"
			}
			what := "VLESS, маскировка " + in.Reality.Dest
			if in.Hysteria != nil {
				what = "Hysteria2 (udp)"
			}
			fmt.Printf("%-4s %-12s порт %-6d %-40s хост %-24s %s\n",
				state, in.Name, in.Port, what, in.LinkHost, encState(in))
		}
		return nil
	case "del":
		fs := flag.NewFlagSet("inbound del", flag.ContinueOnError)
		name := fs.String("name", "", "имя инбаунда")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		in, err := st.InboundByName(ctx, node.ID, *name)
		if err != nil {
			return err
		}
		if err := st.DeleteInbound(ctx, in.ID); err != nil {
			return err
		}
		fmt.Printf("Инбаунд %q удалён. Примените к работающему ядру: eva-manager apply\n", in.Name)
		return nil
	}
	return errors.New("неизвестная подкоманда inbound " + args[0])
}

func encState(in inbound.Inbound) string {
	if h := in.Hysteria; h != nil {
		if h.ObfsPassword != "" {
			return "salamander"
		}
		return "без salamander"
	}
	if in.Reality.Encryption == nil {
		return "encryption выключен"
	}
	e := in.Reality.Encryption
	return "encryption " + strings.Join([]string{e.Mode, e.RTT}, "/")
}
