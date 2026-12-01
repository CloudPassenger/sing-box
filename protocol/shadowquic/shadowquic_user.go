package shadowquic

import (
	"context"
	"hash/maphash"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/usermanager"
	"github.com/sagernet/sing-box/option"
	E "github.com/sagernet/sing/common/exceptions"

	jlstls "github.com/metacubex/jls-tls"
)

var (
	_              adapter.ManagedUserManager[option.ShadowQUICUser] = (*Inbound)(nil)
	userReplaySeed                                                   = maphash.MakeSeed()
)

type userBackend struct {
	inbound *Inbound
}

func (b *userBackend) StableID(user option.ShadowQUICUser) (adapter.UserID, error) {
	if user.Username == "" {
		return "", E.New("empty ShadowQUIC username")
	}
	return adapter.UserID(user.Username), nil
}

func (b *userBackend) FingerprintUser(user option.ShadowQUICUser) uint64 {
	return maphash.Comparable(userReplaySeed, user)
}

func (b *userBackend) Prepare(records []usermanager.Record[option.ShadowQUICUser]) (usermanager.Published, error) {
	credentials := make([]jlstls.JLSUser, 0, len(records))
	for _, record := range records {
		if record.Value.Password == "" {
			return nil, E.New("missing password for ShadowQUIC user ", record.ID)
		}
		credentials = append(credentials, jlstls.JLSUser{Username: string(record.ID), Password: record.Value.Password})
	}
	config := b.inbound.tlsConfig.Clone()
	config.GetConfigForClient = nil
	config.JLSConfig = &jlstls.JLSConfig{Enable: true, ServerName: b.inbound.tlsConfig.JLSConfig.ServerName, Users: credentials}
	return &publishedUsers{inbound: b.inbound, config: config}, nil
}

type publishedUsers struct {
	inbound *Inbound
	config  *jlstls.Config
}

func (p *publishedUsers) Commit() {
	p.inbound.users.Store(p.config)
}

func (h *Inbound) initializeUserManager(ctx context.Context, users []option.ShadowQUICUser) error {
	manager := usermanager.New[option.ShadowQUICUser](&userBackend{inbound: h}, usermanager.Options{})
	if _, err := manager.ReplaceUsers(ctx, 0, "", "", users); err != nil {
		return E.Cause(err, "initialize ShadowQUIC managed users")
	}
	h.userManager = manager
	return nil
}

func (h *Inbound) Generation() adapter.UserGeneration {
	return h.userManager.Generation()
}

func (h *Inbound) ApplyUsers(ctx context.Context, transaction adapter.UserTransaction[option.ShadowQUICUser]) (adapter.UserTransactionResult, error) {
	return h.userManager.ApplyUsers(ctx, transaction)
}

func (h *Inbound) ReplaceUsers(ctx context.Context, expectedGeneration adapter.UserGeneration, requestID string, sourceRevision string, users []option.ShadowQUICUser) (adapter.UserTransactionResult, error) {
	return h.userManager.ReplaceUsers(ctx, expectedGeneration, requestID, sourceRevision, users)
}
