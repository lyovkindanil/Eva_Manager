package server

import (
	"net/http"
	"strings"

	"github.com/lyovkindanil/Eva_Manager/internal/inbound"
	"github.com/lyovkindanil/Eva_Manager/internal/store"
	"github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// XrayCustomView — дополнительный конфиг Xray и что из него выходит.
type XrayCustomView struct {
	// Custom — текст дополнения (JSON) как его сохранил администратор.
	Custom string `json:"custom"`
	// Help — какие ключи принимаются и куда попадают.
	Help string `json:"help"`
	// Config — итоговый конфиг Xray сервера панели (закрытые ключи
	// скрыты); пусто — его не собрать.
	Config string `json:"config"`
	Error  string `json:"error,omitempty"`
}

type xrayCustomInput struct {
	Custom string `json:"custom"`
}

// buildLocal — конфиг Xray сервера панели с дополнением custom.
func (s *Server) buildLocal(r *http.Request, custom string) ([]byte, error) {
	node, err := s.node(r.Context())
	if err != nil {
		return nil, err
	}
	inbs, err := s.Store.Inbounds(r.Context(), node.ID)
	if err != nil {
		return nil, err
	}
	addr := s.XrayAPIAddr
	if addr == "" {
		addr = "127.0.0.1:10085"
	}
	return inbound.Build(inbound.Options{APIAddr: addr, Custom: custom}, inbs)
}

func (s *Server) getXrayCustom(w http.ResponseWriter, r *http.Request) {
	custom, err := s.Store.XrayCustom(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	v := XrayCustomView{Custom: custom, Help: inbound.CustomHelp()}
	if cfg, err := s.buildLocal(r, custom); err != nil {
		v.Error = err.Error()
	} else {
		v.Config = string(inbound.RedactConfig(cfg))
	}
	writeJSON(w, http.StatusOK, v)
}

// putXrayCustom проверяет дополнение (разбор, затем `xray run -test` с
// полным конфигом сервера панели), сохраняет и применяет на всех серверах.
// Отвергнутое дополнение не сохраняется и работающий Xray не трогает.
func (s *Server) putXrayCustom(w http.ResponseWriter, r *http.Request) {
	var in xrayCustomInput
	if !readJSON(w, r, &in) {
		return
	}
	custom := strings.TrimSpace(in.Custom)
	if _, err := inbound.ParseCustom(custom); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg, err := s.buildLocal(r, custom)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if p := s.Xray.Process; p != nil {
		if err := xray.Test(r.Context(), p.Bin, cfg); err != nil {
			writeError(w, http.StatusBadRequest, "Xray отверг конфиг: "+err.Error())
			return
		}
	}
	if err := s.Store.SetSetting(r.Context(), store.SettingXrayCustom, custom); err != nil {
		s.fail(w, err)
		return
	}
	s.applied(w, r, XrayCustomView{Custom: custom, Help: inbound.CustomHelp(), Config: string(inbound.RedactConfig(cfg))}, http.StatusOK)
}
