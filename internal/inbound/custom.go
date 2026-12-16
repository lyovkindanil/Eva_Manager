package inbound

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Дополнительный конфиг Xray — «редактор JSON для опытных». Инбаунды
// по-прежнему строит панель из своей модели (иначе ссылки разошлись бы с
// конфигом), а администратор дописывает то, чего в панели нет: свои
// выходы (WARP, второй сервер), правила маршрутизации, DNS, наблюдение за
// выходами. Частные сети из туннеля остаются закрытыми: правила
// администратора идут после правила панели.

// customKeys — что можно задать, и как это попадает в конфиг.
var customKeys = map[string]string{
	"outbounds":        "добавляются после direct и block",
	"routing":          "rules — после правила панели, balancers — добавляются, domainStrategy — заменяет",
	"dns":              "заменяет",
	"observatory":      "заменяет",
	"burstObservatory": "заменяет",
	"fakedns":          "заменяет",
}

// reservedTags — теги, которые панель занимает сама.
var reservedTags = []string{"direct", "block", "api"}

// CustomHelp — подсказка: какие ключи принимаются.
func CustomHelp() string {
	keys := make([]string, 0, len(customKeys))
	for k := range customKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s — %s; ", k, customKeys[k])
	}
	return strings.TrimSuffix(b.String(), "; ")
}

// ParseCustom проверяет дополнительный конфиг: JSON-объект только с
// разрешёнными ключами, у выходов — протокол и свободный тег. Пусто —
// дополнения нет (nil). Полную проверку делает `xray run -test` при
// применении.
func ParseCustom(raw string) (map[string]any, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("JSON: %w", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("JSON: после объекта лишний текст")
	}
	for k := range m {
		if _, ok := customKeys[k]; !ok {
			if k == "inbounds" {
				return nil, fmt.Errorf("инбаунды задаются в «Подключениях»: из них же строятся ссылки пользователей")
			}
			return nil, fmt.Errorf("ключ %q не принимается. Можно: %s", k, CustomHelp())
		}
	}
	if v, ok := m["outbounds"]; ok {
		list, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("outbounds: ожидался массив")
		}
		seen := map[string]bool{}
		for i, o := range list {
			ob, ok := o.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("outbounds[%d]: ожидался объект", i)
			}
			tag, _ := ob["tag"].(string)
			if p, _ := ob["protocol"].(string); p == "" {
				return nil, fmt.Errorf("outbounds[%d]: нет protocol", i)
			}
			if tag == "" {
				return nil, fmt.Errorf("outbounds[%d]: нужен tag — по нему на выход ссылаются правила", i)
			}
			if slices.Contains(reservedTags, tag) || strings.HasPrefix(tag, "in-") || seen[tag] {
				return nil, fmt.Errorf("outbounds[%d]: тег %q занят", i, tag)
			}
			seen[tag] = true
		}
	}
	if v, ok := m["routing"]; ok {
		r, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("routing: ожидался объект")
		}
		for k, rv := range r {
			switch k {
			case "rules", "balancers":
				if _, ok := rv.([]any); !ok {
					return nil, fmt.Errorf("routing.%s: ожидался массив", k)
				}
			case "domainStrategy":
				if _, ok := rv.(string); !ok {
					return nil, fmt.Errorf("routing.domainStrategy: ожидалась строка")
				}
			default:
				return nil, fmt.Errorf("routing.%s не принимается (rules, balancers, domainStrategy)", k)
			}
		}
	}
	for _, k := range []string{"dns", "observatory", "burstObservatory", "fakedns"} {
		if v, ok := m[k]; ok {
			switch v.(type) {
			case map[string]any:
			case []any:
				if k != "fakedns" {
					return nil, fmt.Errorf("%s: ожидался объект", k)
				}
			default:
				return nil, fmt.Errorf("%s: ожидался объект", k)
			}
		}
	}
	return m, nil
}

// mergeCustom дописывает дополнение администратора в собранный конфиг.
func mergeCustom(cfg, custom map[string]any) {
	for k, v := range custom {
		switch k {
		case "outbounds":
			list, _ := cfg["outbounds"].([]any)
			cfg["outbounds"] = append(list, v.([]any)...)
		case "routing":
			r, _ := cfg["routing"].(map[string]any)
			if r == nil {
				r = map[string]any{}
			}
			for rk, rv := range v.(map[string]any) {
				switch rk {
				case "rules", "balancers":
					list, _ := r[rk].([]any)
					r[rk] = append(list, rv.([]any)...)
				default:
					r[rk] = rv
				}
			}
			cfg["routing"] = r
		default:
			cfg[k] = v
		}
	}
}

// secretKeys — поля конфига с закрытыми ключами: в показанном
// администратору конфиге они заменяются на «…».
var secretKeys = map[string]bool{"privateKey": true, "decryption": true, "key": true, "password": true, "secretKey": true}

// RedactConfig — конфиг для показа в интерфейсе: без закрытых ключей
// Reality, ML-KEM, сертификатов и паролей salamander.
func RedactConfig(cfg []byte) []byte {
	var v any
	if json.Unmarshal(cfg, &v) != nil {
		return nil
	}
	var walk func(any) any
	walk = func(x any) any {
		switch t := x.(type) {
		case map[string]any:
			for k, val := range t {
				if secretKeys[k] {
					if s, ok := val.(string); ok && s == "none" {
						continue
					}
					t[k] = "…"
					continue
				}
				t[k] = walk(val)
			}
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
		}
		return x
	}
	out, _ := json.MarshalIndent(walk(v), "", "  ")
	return out
}
