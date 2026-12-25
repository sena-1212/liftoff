package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/sena-1212/liftoff/internal/appenv"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/secretbox"
	"github.com/sena-1212/liftoff/internal/store"
)

// envVariable은 저장된 변수 하나다. 비밀값과 풀 수 없는 일반 변수에는 값이 없다.
type envVariable struct {
	Name   string  `json:"name"`
	Secret bool    `json:"secret"`
	Value  *string `json:"value,omitempty"`
}

type envResponse struct {
	Variables []envVariable `json:"variables"`
}

// envSet은 넣거나 바꿀 변수 하나다. value가 없으면 지금 값을, secret이 없으면 지금 종류나 이름의 기본 종류를 쓴다.
type envSet struct {
	Name   string  `json:"name"`
	Value  *string `json:"value"`
	Secret *bool   `json:"secret"`
}

type envChangeRequest struct {
	Set   []envSet `json:"set"`
	Unset []string `json:"unset"`
}

func envSets(in []envSet) []appenv.Set {
	out := make([]appenv.Set, len(in))
	for i, v := range in {
		out[i] = appenv.Set(v)
	}
	return out
}

// envMessages는 변수를 넣을 수 없는 까닭의 설명이다.
var envMessages = map[appenv.Code]string{
	appenv.InvalidName:       "a variable name has letters, digits and underscores, and does not start with a digit",
	appenv.ReservedName:      "names that start with LIFTOFF_ are reserved",
	appenv.InvalidValue:      "a value cannot contain NUL",
	appenv.InvalidPort:       "PORT must be a number between 1 and 65535",
	appenv.PortMustBePlain:   "PORT cannot be a secret",
	appenv.ValueRequired:     "a new variable needs a value",
	appenv.CannotBecomePlain: "a secret cannot become a plain variable; remove it and add it again",
	appenv.TooLarge:          "names and values of an app can take up to 65536 bytes in total",
}

// writeEnvError는 넣을 수 없는 변수의 이름과 까닭으로 답한다.
func writeEnvError(w http.ResponseWriter, err *appenv.Error) {
	writeJSON(w, http.StatusBadRequest, errorBody{Error: errorDetail{Code: string(err.Code), Message: envMessages[err.Code], Name: err.Name}})
}

// writeEnv는 저장된 변수로 답한다. 비밀값은 풀지 않는다.
func (s *Server) writeEnv(w http.ResponseWriter, r *http.Request, appID int64, v appenv.Version) {
	out := envResponse{Variables: make([]envVariable, len(v.Vars))}
	for i, stored := range v.Vars {
		out.Variables[i] = envVariable{Name: stored.Name, Secret: stored.Secret}
		if stored.Secret {
			continue
		}
		opened, err := appenv.Open(s.Secrets, appID, v.Vars[i:i+1])
		if errors.Is(err, secretbox.ErrCannotOpen) {
			s.log.ErrorContext(r.Context(), "could not read an environment variable", "app", appID)
			continue
		} else if err != nil {
			s.internalError(w, r, err)
			return
		}
		out.Variables[i].Value = &opened[0].Value
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getUserEnv(w http.ResponseWriter, r *http.Request, u store.User) {
	id, v, err := s.store.AppEnv(r.Context(), u.ID, r.PathValue("name"))
	if err != nil {
		s.writeActionError(w, r, err)
		return
	}
	s.writeEnv(w, r, id, v)
}

// saveUserEnv는 보낸 변수만 바꿔 저장하고 저장된 변수 전체로 답한다. 배포는 만들지 않는다.
func (s *Server) saveUserEnv(w http.ResponseWriter, r *http.Request, u store.User) {
	appID, ok := s.appIDQuery(w, r)
	if !ok {
		return
	}
	var in envChangeRequest
	if !decodeBody(w, r, &in, "expected the variables to set and unset") {
		return
	}
	v, err := s.store.SaveAppEnv(r.Context(), s.Secrets, u.ID, appID, r.PathValue("name"), appenv.Change{Set: envSets(in.Set), Unset: in.Unset})
	if err != nil {
		s.writeActionError(w, r, err)
		return
	}
	s.log.InfoContext(r.Context(), "environment variables saved", "user", u.ID, "app", appID, "set", len(in.Set), "unset", len(in.Unset))
	s.writeEnv(w, r, appID, v)
}

// envDeployRequest는 저장된 변수를 배포하는 방법이다. rebuild가 없으면 배포를 시작할 때 일반 변수가 바뀌었는지로 정한다.
type envDeployRequest struct {
	Rebuild *bool `json:"rebuild"`
}

// deployUserEnv는 저장된 변수로 하는 배포를 접수한다.
func (s *Server) deployUserEnv(w http.ResponseWriter, r *http.Request, u store.User) {
	appID, ok := s.appIDQuery(w, r)
	var in envDeployRequest
	if !ok || !decodeOptionalBody(w, r, &in) {
		return
	}
	id, paused, err := s.requests.RequestEnvDeploy(r.Context(), appID, in.Rebuild, queue.AppCondition{Name: r.PathValue("name"), OwnerID: u.ID})
	if err != nil {
		s.writeActionError(w, r, err)
		return
	}
	s.log.InfoContext(r.Context(), "environment change accepted", "user", u.ID, "app", appID, "deployment", id)
	writeJSON(w, http.StatusAccepted, actionResponse{DeploymentID: &id, AutoDeployPaused: paused})
}

// appIDQuery는 ?id=의 앱 ID를 읽는다. 없거나 틀리면 없는 앱으로 답하고 false를 돌려준다.
func (s *Server) appIDQuery(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil || id <= 0 {
		s.writeActionError(w, r, store.ErrNotFound)
		return 0, false
	}
	return id, true
}
