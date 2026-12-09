package connectors

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/omnira/omnira/internal/channels/ports"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// asPortError traduz o erro do connector para o vocabulário da porta, que é o
// que as camadas de cima sabem interpretar. Sem isso, credencial recusada
// chegaria ao operador como "erro interno do servidor".
func asPortError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrCRMUnauthorized), errors.Is(err, ErrIXCUnauthorized):
		return fmt.Errorf("%w: %v", ports.ErrAuthentication, err)
	case errors.Is(err, ErrCRMNotConfigured), errors.Is(err, ErrIXCNotConfigured):
		return fmt.Errorf("%w: %v", ports.ErrNotConfigured, err)
	case errors.Is(err, ErrCRMUnavailable), errors.Is(err, ErrIXCUnavailable):
		return fmt.Errorf("%w: %v", ports.ErrProviderUnavailable, err)
	case errors.Is(err, ErrIXCNotFound), errors.Is(err, ErrCRMRejected), errors.Is(err, ErrIXCRejected):
		return fmt.Errorf("%w: %v", ports.ErrPermanent, err)
	default:
		return err
	}
}

// Sondas usadas pela aba de Integrações para verificar credencial de ERP.
// Cada uma só lê: "Testar" é um botão, e o operador clica mais de uma vez.

// K3GCRMProbe verifica a credencial do CRM próprio da K3G. O token só vai para onde a política de rede do tenant permite (Net; revisão Codex
// HIGH): o endereço é conferido antes, e o cliente confere de novo a cada conexão (endereço resolvido, sem redirect, sem proxy).
type K3GCRMProbe struct {
	Timeout time.Duration
	Net     CRMNet
}

func (p K3GCRMProbe) Probe(ctx context.Context, fields map[string]string) error {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc == nil {
		return fmt.Errorf("%w: tenant context required", ports.ErrNotConfigured)
	}
	tenant := tc.TenantID.String()
	if err := p.Net.ValidateBaseURL(tenant, fields["base_url"]); err != nil {
		return fmt.Errorf("%w: %v", ports.ErrPermanent, err)
	}
	httpClient, err := p.Net.Client(tenant, p.Timeout)
	if err != nil {
		return err
	}
	client, err := NewK3GCRMClient(K3GCRMConfig{
		BaseURL: fields["base_url"], Token: fields["token"], Timeout: p.Timeout, Client: httpClient,
	})
	if err != nil {
		return asPortError(err)
	}
	return asPortError(client.Ping(ctx))
}

// IXCProbe verifica a credencial do ERP IXC.
type IXCProbe struct{ Timeout time.Duration }

func (p IXCProbe) Probe(ctx context.Context, fields map[string]string) error {
	connector, err := NewIXCConnector(IXCConfig{
		BaseURL: fields["base_url"], User: fields["user"], Token: fields["token"], Timeout: p.Timeout,
	})
	if err != nil {
		return asPortError(err)
	}
	return asPortError(connector.Authenticate(ctx, nil))
}
