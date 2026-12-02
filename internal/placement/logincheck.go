// SPDX-License-Identifier: Apache-2.0

package placement

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marunsct/Platform/internal/resp"
	"github.com/marunsct/Platform/internal/store"
)

// ErrPasswordRefused is a data server that answers and does not accept the login's password.
var ErrPasswordRefused = errors.New("the server refuses the password")

// loginCheckTimeout bounds one attempt to log in.
const loginCheckTimeout = 10 * time.Second

// NewPassword is a new password for a platform-managed role.
func NewPassword() string { return password() }

// CheckLogin logs in once with a binding's login and ends the connection (`maturad reconcile`). It returns
// ErrPasswordRefused when the server says the password is wrong, and another error when the login could not be
// tried.
func CheckLogin(ctx context.Context, c store.LoginCheck, password string) error {
	ctx, cancel := context.WithTimeout(ctx, loginCheckTimeout)
	defer cancel()
	address := net.JoinHostPort(strings.Trim(c.Host, "[]"), strconv.Itoa(c.Port))
	if c.Job.Kind == "valkey" {
		conn, err := dialValkey(ctx, store.InstanceAdmin{User: c.Role, Password: password, SSLMode: c.SSLMode}, address,
			strings.Trim(c.Host, "[]"))
		var refused resp.Error
		if errors.As(err, &refused) && strings.HasPrefix(string(refused), "WRONGPASS") {
			return ErrPasswordRefused
		}
		if err != nil {
			return err
		}
		return conn.Close()
	}
	u := url.URL{Scheme: "postgres", User: url.UserPassword(c.Role, password), Host: address, Path: "/" + c.Database,
		RawQuery: "sslmode=" + url.QueryEscape(c.SSLMode) + "&connect_timeout=5"}
	conn, err := pgx.Connect(ctx, u.String())
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "28P01" { // invalid_password
		return ErrPasswordRefused
	}
	if err != nil {
		return err
	}
	return conn.Close(context.WithoutCancel(ctx))
}
