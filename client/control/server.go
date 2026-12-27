package control

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// ErrStopping reports that the client exited before completing a request.
var ErrStopping = errors.New("client stopping")

// Serve starts the authenticated local control API and returns its cleanup
// function. desktop marks a client a desktop started, which a desktop stops
// when it closes.
func Serve(settings, endpoint, build string, desktop bool, reload func(context.Context, *CheckoutChange) (string, error), register func(*http.ServeMux)) (func(), error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		listener.Close()
		return nil, err
	}
	token := hex.EncodeToString(secret[:])
	path := settings + ".control"
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if os.IsExist(err) {
		if err = os.Remove(path); err == nil {
			file, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		}
	}
	if err != nil {
		listener.Close()
		return nil, err
	}
	_, err = fmt.Fprintf(file, "%s\n%s\n", listener.Addr(), token)
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		listener.Close()
		os.Remove(path)
		return nil, fmt.Errorf("write client control address: %v %v", err, closeErr)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(BuildHeader, build)
		if desktop {
			w.Header().Set(DesktopHeader, "true")
		}
		fmt.Fprintln(w, endpoint)
	})
	apply := func(w http.ResponseWriter, r *http.Request, change *CheckoutChange) {
		result, err := reload(r.Context(), change)
		if err != nil {
			if errors.Is(err, ErrStopping) {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
			}
			return
		}
		if strings.HasPrefix(result, "Rejected configuration:") {
			w.WriteHeader(http.StatusUnprocessableEntity)
		}
		fmt.Fprintln(w, result)
	}
	mux.HandleFunc("POST /reload", func(w http.ResponseWriter, r *http.Request) { apply(w, r, nil) })
	mux.HandleFunc("PATCH /checkout", func(w http.ResponseWriter, r *http.Request) {
		var change CheckoutChange
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&change); err != nil ||
			(change.ProjectsDirectory == nil) == (change.Project == "") ||
			(change.Project == "" && change.Checkout != "") ||
			(change.Recreate && change.Checkout == "") ||
			(change.ExcludeExecution != nil && (change.Project == "" || change.Checkout != "")) {
			http.Error(w, "invalid checkout change", http.StatusBadRequest)
			return
		}
		apply(w, r, &change)
	})

	if register != nil {
		register(mux)
	}
	authenticated := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
	srv := &http.Server{Handler: authenticated, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	go srv.Serve(listener)
	return func() {
		srv.Close()
		os.Remove(path)
	}, nil
}
