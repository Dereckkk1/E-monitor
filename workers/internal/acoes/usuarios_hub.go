package acoes

import (
	"context"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"radiocheck/internal/hub"
	"radiocheck/internal/users"
)

// ── Anti-eco ────────────────────────────────────────────────────────────────

type chaveSemEco struct{}

// ComSemEco marca o contexto como "esta mudança VEIO do hub". O receptor do hub
// (`user.upsert`, em handlers/hubsync.go) passa por aqui: o que ele aplica NÃO
// pode voltar ao hub como `usuario.upsert`, senão os dois lados ficariam
// repassando o mesmo evento um ao outro para sempre — spec do hub
// 2026-12-10-sync-usuarios-hub-emonitor, "Anti-eco".
//
// É valor de CONTEXTO, e não campo do Servico, porque o Servico é compartilhado
// entre pedidos (o do MCP vive o processo inteiro): uma flag nele marcaria como
// "vinda do hub" a edição de um admin que chegasse ao mesmo tempo.
func ComSemEco(ctx context.Context) context.Context {
	return context.WithValue(ctx, chaveSemEco{}, true)
}

func semEco(ctx context.Context) bool {
	v, _ := ctx.Value(chaveSemEco{}).(bool)
	return v
}

// ── Emissão ─────────────────────────────────────────────────────────────────

// papelDoCliente é o papel do banco que o hub conhece como "cliente". Só ele
// sincroniza: admin e operator são internos e nunca saem daqui.
const papelDoCliente = "viewer"

// avisarHubDoUsuario manda `usuario.upsert` (ou `usuario.desativar`, quando a
// mudança foi ativo → inativo) FORA do caminho da resposta, pelo mesmo
// fire-and-forget do `cliente.upsert`: o cadastro de usuário não pode depender
// de o hub estar de pé, e o evento que se perder é recuperado pela reconciliação
// diária (`GET /v1/internal/hub/users`).
//
// `antes` é o usuário ANTES da mudança (nil na criação); `depois`, o resultado.
//
// Não emite quando: o contexto veio do receptor do hub (anti-eco); o hub não
// está configurado; o usuário não é `viewer` (internos nunca saem).
func (s *Servico) avisarHubDoUsuario(ctx context.Context, antes, depois *users.User) {
	if semEco(ctx) || !s.hubConfigurado() || depois == nil || depois.Role != papelDoCliente {
		return
	}
	emitidoEm := time.Now().UTC().Format(FormatoISO)
	eventID := uuid.NewString()
	h := s.Hub

	// ATIVO → INATIVO é o único caso do `usuario.desativar`. Edição de quem já
	// estava inativo (nome, carteira) vai como upsert com ativo=false, que o hub
	// também trata como desativação.
	if !depois.IsActive && antes != nil && antes.IsActive {
		dados := hub.UsuarioDesativar{
			EventID:   eventID,
			EmitidoEm: emitidoEm,
			Usuario: hub.UsuarioDesativarDados{
				ID: depois.ID.String(), HubID: copiaTexto(depois.HubID), Email: depois.Email,
			},
		}
		s.emSegundoPlano(func() { emitirUsuarioNoHub(h, "usuario.desativar", depois.ID, dados) })
		return
	}

	// Os campos são copiados AQUI, síncrono, como no cliente: a emissão não lê
	// `depois` depois que o chamador seguiu adiante.
	clientes := make([]string, 0, len(depois.ClientIDs))
	for _, c := range depois.ClientIDs {
		clientes = append(clientes, c.String())
	}
	dados := hub.UsuarioUpsert{
		EventID:   eventID,
		EmitidoEm: emitidoEm,
		Usuario: hub.UsuarioDados{
			ID:           depois.ID.String(),
			HubID:        copiaTexto(depois.HubID),
			Email:        depois.Email,
			Nome:         depois.Name,
			Telefone:     copiaTexto(depois.Phone),
			Ativo:        depois.IsActive,
			Papel:        depois.Role,
			Clientes:     clientes,
			AtualizadoEm: depois.UpdatedAt.UTC().Format(FormatoISO),
		},
	}
	s.emSegundoPlano(func() { emitirUsuarioNoHub(h, "usuario.upsert", depois.ID, dados) })
}

func copiaTexto(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func emitirUsuarioNoHub(h AvisoHub, tipo string, id uuid.UUID, dados any) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.Emitir(ctx, tipo, dados); err != nil {
		// Log e mais nada, como no cliente: o payload tem e-mail e NÃO vai ao log.
		zap.L().Error("hub: "+tipo+" falhou",
			zap.String("user_id", id.String()), zap.Error(err))
	}
}

// FormatoISO é o ISO 8601 com milissegundos em UTC ("2026-12-10T15:04:05.000Z"),
// o mesmo que o `toISOString()` do JS produz do outro lado. Milissegundo, e não
// segundo: o `atualizadoEm` é comparado com `updatedAt` do hub pela regra da
// última alteração, e dois eventos no mesmo segundo precisam ter ordem.
const FormatoISO = "2006-01-02T15:04:05.000Z"

// ApagarUsuario faz o soft delete e, se o usuário era `viewer`, manda
// `usuario.desativar` ao hub: "desativar vence sempre" — quem sai do E-monitor
// perde também o acesso ao hub. Mesmas guardas da emissão normal (só viewer,
// nunca com ComSemEco). Idempotente: usuário já apagado ou inexistente devolve
// pgx.ErrNoRows como o repositório, e nada é emitido.
func (s *Servico) ApagarUsuario(ctx context.Context, id uuid.UUID) error {
	antes, gerr := s.Usuarios.Get(ctx, id)
	if err := s.Usuarios.SoftDelete(ctx, id); err != nil {
		return err
	}
	if gerr != nil || antes == nil || semEco(ctx) || !s.hubConfigurado() || antes.Role != papelDoCliente {
		return nil
	}
	dados := hub.UsuarioDesativar{
		EventID:   uuid.NewString(),
		EmitidoEm: time.Now().UTC().Format(FormatoISO),
		Usuario: hub.UsuarioDesativarDados{
			ID: antes.ID.String(), HubID: copiaTexto(antes.HubID), Email: antes.Email,
		},
	}
	h := s.Hub
	s.emSegundoPlano(func() { emitirUsuarioNoHub(h, "usuario.desativar", antes.ID, dados) })
	return nil
}
