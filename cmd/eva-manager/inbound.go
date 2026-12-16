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
		proto := fs.String("protocol", inbound.ProtocolVLESS, "протокол: vless (Reality), vless-tls или hysteria2")
		transport := fs.String("transport", inbound.TransportTCP, "vless-tls: tcp (Vision), ws или grpc")
		acme := fs.Bool("acme", false, "vless-tls, hysteria2: сертификат Let's Encrypt на домен --host (иначе самоподписанный)")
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
			in, err = inbound.NewHysteria2(store.NewID(), node.ID, *name, *port, *host, *acme, *obfs, *masq)
		case inbound.ProtocolVLESSTLS:
			in, err = inbound.NewVLESSTLS(store.NewID(), node.ID, *name, *port, *host, *transport, *acme)
		default:
			err = fmt.Errorf("протокол %q не поддерживается (vless, vless-tls или hysteria2)", *proto)
		}
		if err != nil {
			return err
		}
		if err := st.CreateInbound(ctx, in); err != nil {
			return err
		}
		if c := in.Certs(); c != nil {
			fmt.Printf("Инбаунд %s %q создан: %s:%d/%s, %s\n", what(in), in.Name, in.LinkHost, in.Port, in.Network(), encState(in))
			if c.ACME {
				fmt.Printf("  сертификат Let's Encrypt на %s: сервер получит его сам (нужен свободный TCP-порт 80)\n", in.LinkHost)
			} else {
				pin, _ := c.PinSHA256()
				fmt.Printf("  самоподписанный сертификат, pinSHA256 %s\n", pin)
			}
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
			fmt.Printf("%-4s %-12s порт %-6d %-40s хост %-24s %s\n",
				state, in.Name, in.Port, what(in), in.LinkHost, encState(in))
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

// what — протокол инбаунда для вывода.
func what(in inbound.Inbound) string {
	switch {
	case in.Hysteria != nil:
		return "Hysteria2 (udp)"
	case in.TLS != nil:
		return "VLESS TLS, " + in.TLS.Transport
	}
	return "VLESS, маскировка " + in.Reality.Dest
}

func encState(in inbound.Inbound) string {
	if t := in.TLS; t != nil {
		if t.ACME {
			return "Let's Encrypt"
		}
		return "самоподписанный сертификат"
	}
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
