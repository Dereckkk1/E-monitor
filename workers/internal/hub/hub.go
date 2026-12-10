// Package hub fala com o E-Hub (Central de Clientes) — RFC-001 §7.
//
// O hub é dono da IDENTIDADE (quem é, e-mail, nome, ativo/inativo, a que
// cliente pertence). O E-monitor continua dono da AUTORIZAÇÃO interna — role e
// escopo de cliente —, que o hub nunca toca (decisão D9).
//
// Este pacote faz uma coisa só: trocar o código de uso único que chegou na URL
// pelos dados do usuário, numa chamada server-to-server autenticada pela chave
// desta plataforma.
package hub

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// UserPayload espelha a resposta do exchange (RFC §7.2), campo a campo.
type UserPayload struct {
	HubUserID        string          `json:"hubUserId"`
	Email            string          `json:"email"`
	Name             string          `json:"name"`
	Phone            *string         `json:"phone"`
	Level            string          `json:"level"` // "internal" | "client"
	Client           *ClientPayload  `json:"client"`
	ProvisionProfile json.RawMessage `json:"provisionProfile"`
	ExternalID       *string         `json:"externalId"`
}

// ClientPayload é o cliente dono do usuário. nil quando level == "internal".
type ClientPayload struct {
	HubClientID string  `json:"hubClientId"`
	Name        string  `json:"name"`
	CNPJ        *string `json:"cnpj"`
}

// Error carrega o status HTTP que o handler deve devolver ao navegador.
//
// Sem isto, toda falha do hub viraria 500 e a pessoa leria "erro no servidor"
// quando o problema era um código expirado — que se resolve clicando de novo.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

// ErrNotConfigured é o caso "esta instalação não tem SSO ligado".
var ErrNotConfigured = &Error{
	Status:  http.StatusServiceUnavailable,
	Message: "integração com a Central de Clientes não está configurada",
}

// Client troca códigos com o hub. Zero value não serve — use New.
type Client struct {
	baseURL     string
	platformKey string
	http        *http.Client
}

// New constrói o cliente. `baseURL` e `platformKey` vazios são permitidos: o
// Exchange devolve ErrNotConfigured, e é o handler que traduz isso em 503. A
// API sobe normalmente sem a integração.
func New(baseURL, platformKey string) *Client {
	return &Client{
		baseURL:     baseURL,
		platformKey: platformKey,
		// Timeout porque isto acontece DENTRO do login de alguém: sem ele, um
		// hub pendurado deixaria a pessoa olhando um spinner até o navegador
		// desistir sozinho.
		http: &http.Client{Timeout: 10 * time.Second},
	}
}

/*
NewComTimeout é o `New` com outro teto de espera.

⚠️ Existe porque os 10s do `New` são curtos DEMAIS para o `campanha.upsert`, e
não podem ser aumentados lá: aquele mesmo cliente serve o `Exchange`, que roda
dentro de um login e não pode segurar uma pessoa olhando spinner.

O problema medido: ao tratar um `campanha.upsert`, o hub CHAMA DE VOLTA o
E-monitor (`GET /v1/internal/hub/campaigns/{id}`) e espera até 15s por essa
resposta. Numa ida-e-volta legítima de 10 a 16 segundos, o hub termina, grava a
proposta e responde 200 — e este lado já desistiu aos 10s e leu erro. A campanha
nunca é marcada, o job a reemite de 15 em 15 minutos para sempre, e cada
repetição escreve mais uma linha no AuditLog de lá, que não tem TTL.

Quem espera aqui é um job, não uma pessoa: pode esperar mais que o outro lado.
*/
func NewComTimeout(baseURL, platformKey string, timeout time.Duration) *Client {
	c := New(baseURL, platformKey)
	c.http = &http.Client{Timeout: timeout}
	return c
}

// Configured diz se esta instalação tem a integração ligada.
func (c *Client) Configured() bool {
	return c != nil && c.baseURL != "" && c.platformKey != ""
}

// ChaveConfere autentica uma requisição que o HUB fez para cá — o sentido
// oposto do Exchange (RFC-001 §9.2).
//
// A MESMA chave serve nas duas direções, e isso é decisão, não acaso: uma chave
// nova exigiria variável de ambiente nova, e variável nova neste repositório
// significa lembrar do bloco `environment:` explícito do compose. Foi
// exatamente o esquecimento que fez o SSO responder 503 em produção com tudo
// aparentemente certo no `.env` (PR #8). Reusar `HUB_PLATFORM_KEY` remove a
// classe inteira do problema.
//
// Devolve um acessor booleano em vez de expor a chave: quem chama precisa saber
// se confere, não qual é.
//
// `subtle.ConstantTimeCompare` porque a comparação acontece antes de qualquer
// autenticação — é a própria autenticação — e `==` em string vaza o prefixo
// comum pelo tempo de resposta.
func (c *Client) ChaveConfere(apresentada string) bool {
	if !c.Configured() || apresentada == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.platformKey), []byte(apresentada)) == 1
}

// Exchange troca o código pelos dados do usuário.
//
// O corpo da resposta é lido com limite: o hub é um serviço confiável, mas
// "confiável" não é "incapaz de responder um gigabyte por engano", e isto roda
// no caminho de um login.
const maxBody = 1 << 20 // 1 MiB

func (c *Client) Exchange(ctx context.Context, code string) (*UserPayload, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}

	body, err := json.Marshal(map[string]string{"code": code})
	if err != nil {
		return nil, &Error{Status: http.StatusInternalServerError, Message: "erro interno"}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/api/sso/exchange", bytes.NewReader(body))
	if err != nil {
		return nil, &Error{Status: http.StatusInternalServerError, Message: "erro interno"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Platform-Key", c.platformKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, &Error{
			Status:  http.StatusBadGateway,
			Message: "não foi possível falar com a Central de Clientes",
		}
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		// segue abaixo
	case http.StatusGone:
		return nil, &Error{
			Status:  http.StatusGone,
			Message: "este link de acesso expirou ou já foi usado",
		}
	case http.StatusUnauthorized:
		// A chave DESTA plataforma foi recusada. Não é culpa de quem clicou, e
		// devolver 401 numa rota de login convidaria o frontend a tentar
		// renovar uma sessão que não existe.
		return nil, &Error{
			Status:  http.StatusServiceUnavailable,
			Message: "integração com a Central de Clientes indisponível",
		}
	case http.StatusForbidden:
		return nil, &Error{
			Status:  http.StatusForbidden,
			Message: "seu acesso a este produto não está liberado na Central de Clientes",
		}
	default:
		return nil, &Error{
			Status:  http.StatusBadGateway,
			Message: "a Central de Clientes respondeu com erro",
		}
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, &Error{Status: http.StatusBadGateway, Message: "resposta ilegível da Central de Clientes"}
	}
	var out UserPayload
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, &Error{Status: http.StatusBadGateway, Message: "a Central de Clientes respondeu de forma inesperada"}
	}
	if out.HubUserID == "" || out.Email == "" {
		return nil, &Error{Status: http.StatusBadGateway, Message: "a Central de Clientes respondeu de forma inesperada"}
	}
	return &out, nil
}

// AsError extrai o *Error de um erro do pacote. Devolve ok=false para qualquer
// outra coisa, que o handler deve tratar como 500.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// String é usado só em log/diagnóstico; nunca inclui o código nem a chave.
func (e *Error) String() string { return fmt.Sprintf("hub: %d %s", e.Status, e.Message) }

// ── A porta de eventos do hub (desenho de 2026-09-16) ───────────────────────

// ClienteUpsert são os campos que a porta do hub lê.
//
// ⚠️ Todo campo opcional é ponteiro COM `omitempty`, e isso é o contrato, não
// estilo: do outro lado, campo ausente significa "não falei dele" e campo
// presente significa "é este o valor de hoje". Um `string` comum viajaria como
// `""` e diria ao hub que o cliente não tem cidade.
type ClienteUpsert struct {
	IDNaPlataforma  string  `json:"idNaPlataforma"`
	Nome            string  `json:"nome"`
	CNPJ            *string `json:"cnpj,omitempty"`
	LogoURL         *string `json:"logoUrl,omitempty"`
	ContatoNome     *string `json:"contatoNome,omitempty"`
	ContatoEmail    *string `json:"contatoEmail,omitempty"`
	ContatoTelefone *string `json:"contatoTelefone,omitempty"`
	Cidade          *string `json:"cidade,omitempty"`
	UF              *string `json:"uf,omitempty"`
}

// UsuarioUpsert é o `dados` do evento `usuario.upsert` — spec do hub
// 2026-12-10-sync-usuarios-hub-emonitor, seção "E-monitor → hub".
//
// `Usuario.HubID` e `Usuario.Telefone` SEMPRE viajam (nulos quando não há): o
// contrato escreve `hubId|null` e `telefone|null`, e o hub lê "chave presente
// com null" como "não tem", não como "não falei". Por isso não têm `omitempty`.
type UsuarioUpsert struct {
	EventID   string       `json:"eventId"`
	EmitidoEm string       `json:"emitidoEm"`
	Usuario   UsuarioDados `json:"usuario"`
}

// UsuarioDados é o usuário dentro do `usuario.upsert`.
type UsuarioDados struct {
	ID           string   `json:"id"`
	HubID        *string  `json:"hubId"`
	Email        string   `json:"email"`
	Nome         string   `json:"nome"`
	Telefone     *string  `json:"telefone"`
	Ativo        bool     `json:"ativo"`
	Papel        string   `json:"papel"`
	Clientes     []string `json:"clientes"`
	AtualizadoEm string   `json:"atualizadoEm"`
}

// UsuarioDesativar é o `dados` do evento `usuario.desativar`.
type UsuarioDesativar struct {
	EventID   string                `json:"eventId"`
	EmitidoEm string                `json:"emitidoEm"`
	Usuario   UsuarioDesativarDados `json:"usuario"`
}

// UsuarioDesativarDados é o usuário dentro do `usuario.desativar`.
type UsuarioDesativarDados struct {
	ID    string  `json:"id"`
	HubID *string `json:"hubId"`
	Email string  `json:"email"`
}

// CampanhaUpsert são os DOIS ids que a porta do hub lê. Só ids, de propósito:
// o hub busca nome, datas e status em `GET /v1/internal/hub/campaigns/{id}`,
// com a chave que ele já tem.
//
// ⚠️ Mandar os dados aqui criaria uma SEGUNDA fonte da verdade para nome, datas
// e status — e quando ela divergisse da primeira (evento perdido, retentativa
// fora de ordem) não haveria como saber qual está certa. Buscando, o hub lê
// sempre o estado atual.
type CampanhaUpsert struct {
	IDNaPlataforma        string `json:"idNaPlataforma"`
	IDClienteNaPlataforma string `json:"idClienteNaPlataforma"`
	// ⚠️ HubCode é a EXCEÇÃO ao "só ids" do comentário acima, e não contradiz o
	// motivo dele: ele não é DADO da campanha que o hub possa buscar de volta —
	// é o ENDEREÇO de onde ela vai morar lá. O hub não tem como descobri-lo
	// perguntando, porque quem o escolheu foi a pessoa que cadastrou aqui.
	//
	// Sem ele o hub IGNORA o evento (regra do corte, §6.1 da spec). Um evento
	// sem código não é erro nem retentativa: é campanha que não entra, e nada
	// em tela nenhuma denuncia.
	HubCode string `json:"hubCode"`
}

type envelopeEvento struct {
	Tipo       string `json:"tipo"`
	OcorridoEm string `json:"ocorridoEm"`
	Dados      any    `json:"dados"`
}

// Emitir avisa o hub de uma mutação que aconteceu AQUI — o sentido oposto do
// que o `hubsync.go` recebe.
//
// `ocorridoEm` é carimbado aqui, em UTC, e é a guarda de ORDEM do hub: sem ele
// um retrato antigo sobrescreveria um dado novo. Não é auditoria.
//
// ⚠️ O hub recusa `ocorridoEm` mais de 5 minutos no futuro. Relógio da VM
// adiantado faz TODA emissão voltar 400 — e o sintoma (nada chega ao hub) não
// aponta para o relógio.
/*
RespostaEvento é o corpo que o hub devolve num 200 de `/api/platform/events`.

⚠️ ELE IMPORTA, e ignorá-lo foi um defeito medido em 2026-09-21. O hub responde
**200** mesmo quando DESCARTA o evento pela regra dele: `{"acao":"ignorado",
"motivo":"codigo-inexistente"}` (e também `cliente-divergente`,
`codigo-malformado`, `sem-codigo`, `cliente-sem-par`…). Ler só o status faz
"aceitei a requisição" passar por "levei o evento a sério" — e quem grava
`hub_notified_at` com base nisso tira a campanha da fila de reemissão PARA
SEMPRE, sem ela nunca ter chegado ao hub. A rede de segurança do §8 estaria
fechando o próprio buraco que existe para vigiar.
*/
type RespostaEvento struct {
	Acao   string `json:"acao"`
	Motivo string `json:"motivo"`
}

// Ignorado diz se o hub descartou o evento pela regra dele. `ignorado` é o
// vocabulário do próprio controller de lá (`platformEventsController.ts`), e
// todo desfecho de recusa chega com essa ação — o motivo é que varia.
func (r *RespostaEvento) Ignorado() bool { return r != nil && r.Acao == "ignorado" }

// Emitir avisa o hub e descarta o que ele respondeu. Serve a quem não tem o que
// fazer com o desfecho; quem PRECISA saber se o evento entrou usa
// `EmitirComResposta`.
func (c *Client) Emitir(ctx context.Context, tipo string, dados any) error {
	_, err := c.EmitirComResposta(ctx, tipo, dados)
	return err
}

func (c *Client) EmitirComResposta(ctx context.Context, tipo string, dados any) (*RespostaEvento, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}

	body, err := json.Marshal(envelopeEvento{
		Tipo:       tipo,
		OcorridoEm: time.Now().UTC().Format(time.RFC3339),
		Dados:      dados,
	})
	if err != nil {
		return nil, &Error{Status: http.StatusInternalServerError, Message: "erro interno"}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/api/platform/events", bytes.NewReader(body))
	if err != nil {
		return nil, &Error{Status: http.StatusInternalServerError, Message: "erro interno"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Platform-Key", c.platformKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, &Error{
			Status:  http.StatusBadGateway,
			Message: "não foi possível falar com a Central de Clientes",
		}
	}
	defer resp.Body.Close()
	// Drena o corpo antes de fechar: sem isto a conexão não volta para o pool
	// keep-alive, e cada cliente criado abre um socket novo.
	//
	// ⚠️ SEM `io.LimitReader`, ao contrário do `Exchange`. Lá o limite protege a
	// memória, porque o corpo é lido com `io.ReadAll` e alocado inteiro. Aqui o
	// destino é `io.Discard` e o `io.Copy` usa buffer fixo — não há o que
	// limitar. E limitar seria contraproducente: um corpo maior que o teto (a
	// página de erro HTML de um proxy mal configurado, por exemplo) pararia no
	// meio, a conexão não seria reaproveitada, e o drain deixaria de cumprir a
	// única razão de existir. O teto real é o `Timeout` do `http.Client`.
	// ⚠️ O drain agora é DEFERIDO, e não imediato: o corpo passou a ser lido
	// (a `RespostaEvento` diz se o hub aceitou ou ignorou), e drenar antes
	// deixaria o decoder sem nada. O que o defer faz é garantir que o resto do
	// corpo — o que o decoder não consumiu — seja escoado antes do Close, que é
	// a condição para a conexão voltar ao pool keep-alive.
	defer func() { _, _ = io.Copy(io.Discard, resp.Body) }()

	if resp.StatusCode != http.StatusOK {
		// Ao contrário do `Exchange`, SEM tradução por status. Lá o erro vira a
		// tela que alguém vê no meio de um login, então 401 vira 503 e 410 vira
		// "link expirado". Aqui ninguém está esperando: pelo §5 do desenho, a
		// criação do cliente nunca falha por causa disto e o erro só vai para
		// log. Traduzir esconderia do log o status que o hub de fato devolveu.
		return nil, &Error{
			Status:  resp.StatusCode,
			Message: fmt.Sprintf("a Central de Clientes recusou o evento %s", tipo),
		}
	}

	var out RespostaEvento
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&out); err != nil {
		/* 200 com corpo ilegível. NÃO é erro de entrega: o hub respondeu que
		   aceitou, e o corpo é informação extra. Devolver erro aqui faria o job
		   reemitir para sempre uma campanha que CHEGOU — trocaria um defeito
		   silencioso por outro, na direção oposta.

		   Um envelope novo do hub cai aqui ou decodifica com `acao` vazio; os
		   dois levam a "não foi ignorado", que é o comportamento que existia
		   antes desta mudança. */
		return &RespostaEvento{}, nil
	}
	return &out, nil
}

// CampanhaDoHub é a resposta de `GET /api/platform/campaigns/by-code/{code}`,
// campo a campo (spec do hub 2026-09-18 §5).
type CampanhaDoHub struct {
	HubCampaignID string `json:"hubCampaignId"`
	Nome          string `json:"nome"`
	// 'YYYY-MM-DD', dia de calendário SEM fuso: são datas de veiculação, não
	// instantes. Ficam como string de propósito — convertê-las para time.Time
	// aqui obrigaria a escolher um fuso, e escolher errado desloca o começo da
	// campanha em um dia.
	Inicio  string `json:"inicio"`
	Fim     string `json:"fim"`
	Cliente struct {
		ID   string `json:"id"`
		Nome string `json:"nome"`
		// O `emonitorClientId` do cliente no hub — a ponte. Vazio quando o
		// cliente do hub ainda não foi ligado a este E-monitor, que é estado
		// normal e NÃO é erro: quem decide o que fazer é o handler.
		//
		// ⚠️ O controller do hub manda `null` e não campo ausente, com um
		// comentário dizendo que é para o E-monitor separar "não tem ponte" de
		// "versão velha do hub". **Este lado não consegue fazer essa
		// distinção**, e trocar para `*string` NÃO resolve: medido, o
		// `encoding/json` do Go deixa o ponteiro nil tanto para `null` quanto
		// para campo ausente. Separá-los exigiria `json.RawMessage` ou um
		// `UnmarshalJSON` próprio. Hoje é latente — os dois casos levam ao mesmo
		// desfecho (aceita) —, e vira defeito no dia em que alguém quiser "hub
		// velho → âmbar, peça deploy". Fica registrado, não consertado.
		IDNaPlataforma string `json:"idNaPlataforma"`
		// CNPJ do cliente do hub como foi digitado lá (pode ter máscara); `null`
		// vira "". Serve só para a regra da ligação (CNPJ divergente trava) e
		// NÃO desce para o navegador: o `GET /hub-codes` monta o próprio `cliente`.
		CNPJ string `json:"cnpj"`
	} `json:"cliente"`

	// Codigo é a forma CANÔNICA do código consultado — calculada aqui, não
	// devolvida pelo hub.
	//
	// ⚠️ Existe para quem GRAVA não ter de lembrar de normalizar. A justificativa
	// inteira desta função é "o que não funciona é gravar cru", e antes disto o
	// canônico era calculado, usado na URL e jogado fora: `campaigns.hub_code`
	// dependia de duas tasks futuras chamarem `NormalizaCodigo` por conta
	// própria. Fazer a coisa certa ser a mais fácil vale mais que um aviso.
	Codigo string `json:"-"`
}

// ConferirCodigo pergunta ao hub de quem é um código.
//
// ⚠️ Leitura pura: não cria nem amarra nada. Quem amarra é o `campanha.upsert`
// depois que a campanha existe aqui. Serve para a tela mostrar no que a pessoa
// está amarrando ANTES de salvar, e para o `Create` recusar código inválido.
func (c *Client) ConferirCodigo(ctx context.Context, code string) (*CampanhaDoHub, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}

	// ⚠️ Normaliza ANTES de sair, e recusa daqui o que nem é código. Perguntar
	// ao hub por "banana" gasta uma ida à rede para receber o 404 que dá para
	// dar aqui — e num campo que confere ao sair do foco, isso é uma ida por
	// digitação abandonada.
	canonico := NormalizaCodigo(code)
	if canonico == "" {
		return nil, &Error{Status: http.StatusNotFound, Message: "código não encontrado na Central de Clientes"}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.baseURL+"/api/platform/campaigns/by-code/"+url.PathEscape(canonico), nil)
	if err != nil {
		return nil, &Error{Status: http.StatusInternalServerError, Message: "erro interno"}
	}
	req.Header.Set("X-Hub-Platform-Key", c.platformKey)

	resp, err := c.http.Do(req)
	if err != nil {
		// ⚠️ 503 e não o 502 que o `Exchange` usa logo acima. A decisão 2 da
		// spec diz que hub fora do ar NÃO trava o cadastro, e para isso a tela
		// precisa separar "não deu para conferir agora" (âmbar, siga) de "este
		// código é de outro cliente" (vermelho, pare). É o mesmo status do
		// `ErrNotConfigured`, e isso também é certo: instalação sem hub e hub
		// mudo dão a mesma tela.
		return nil, &Error{Status: http.StatusServiceUnavailable, Message: "a Central de Clientes não respondeu"}
	}
	// ⚠️ DRENA o corpo antes de fechar, como o `Emitir` faz oito dezenas de
	// linhas acima (e explica em 8 linhas). Sem isto a conexão não volta para o
	// pool keep-alive e cada chamada abre um socket novo — medido: 5 chamadas
	// com 404 abriam 5 conexões, contra 1 quando o corpo é lido até o fim. E o
	// 404 aqui é o caminho NORMAL, não o excepcional: é o que acontece toda vez
	// que alguém erra uma letra num campo que confere ao sair do foco. Em
	// produção o hub é HTTPS, então cada uma paga TCP + TLS inteiros.
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode == http.StatusNotFound {
		return nil, &Error{Status: http.StatusNotFound, Message: "código não encontrado na Central de Clientes"}
	}
	if resp.StatusCode != http.StatusOK {
		/* ⚠️ 503, e não o 502 de "resposta que chegou e não dá para usar".
		   O eixo que importa não é "chegou × não chegou" — é "é problema do
		   código que a pessoa digitou × é problema NOSSO", porque é a única
		   decisão que a tela toma. Por esse eixo, só o 404 é dela.

		   E os dois status mais prováveis aqui são justamente nossos: o hub
		   devolve **401** para chave errada E para produto desativado, de
		   propósito e identicamente (§11.3 da spec) — desmarcar "Visível no
		   portal" pintaria de vermelho todo cadastro e mandaria a operação
		   caçar um código que está perfeito; e **429**, porque o limitador de
		   lá é por IP, ou seja, a plataforma inteira divide o balde com o job
		   de reemissão que dispara de 15 em 15 minutos.

		   O número vai na mensagem para o log não perder o diagnóstico — que é
		   a parte legítima do 502 que estava aqui. */
		return nil, &Error{Status: http.StatusServiceUnavailable,
			Message: fmt.Sprintf("a Central de Clientes respondeu %d", resp.StatusCode)}
	}

	var out CampanhaDoHub
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&out); err != nil {
		return nil, &Error{Status: http.StatusBadGateway, Message: "resposta ilegível da Central de Clientes"}
	}
	/* ⚠️ A guarda de campo mínimo, igual à que o `Exchange` tem. Sem ela, um 200
	   de forma inesperada — envelope novo (`{data:{…}}`), rota que mudou, proxy
	   respondendo 200 com JSON próprio — vira sucesso com tudo vazio. E aí a
	   barreira do §4.4 falha EM ABERTO: o handler lê `IDNaPlataforma == ""` como
	   "sem ponte, aceita", e QUALQUER código passa, inclusive inexistente. Este
	   ecossistema já foi mordido por envelope que quebra contrato de fora e por
	   200 mentiroso de SPA. */
	if out.HubCampaignID == "" {
		return nil, &Error{Status: http.StatusBadGateway, Message: "resposta ilegível da Central de Clientes"}
	}
	out.Codigo = canonico
	return &out, nil
}

// RespostaLigar é o corpo de 200 de `POST /api/platform/clientes/ligar`.
type RespostaLigar struct {
	Acao      string `json:"acao"`
	ClienteID string `json:"clienteId"`
}

/*
LigarCliente pede ao hub para gravar `idNaPlataforma` no cliente DONO do código
(spec do hub 2026-10-22 §4.2). O hub acha o dono pelo código; este lado não
manda id de cliente do hub nenhum.

⚠️ Só o 409 é "não": o hub achou outro cliente dele usando este id e coletando.
Todo o resto (401, 404 de hub ainda sem a rota, 429, 5xx, rede) é "não deu
agora" e vira 503 — o botão diz "aperte de novo", e o lado local já gravado é
idempotente.
*/
func (c *Client) LigarCliente(ctx context.Context, code, idNaPlataforma string) (*RespostaLigar, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	codigo := NormalizaCodigo(code)
	if codigo == "" {
		codigo = code
	}
	body, _ := json.Marshal(map[string]string{"hubCode": codigo, "idNaPlataforma": idNaPlataforma})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/api/platform/clientes/ligar", bytes.NewReader(body))
	if err != nil {
		return nil, &Error{Status: http.StatusInternalServerError, Message: "erro interno"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Platform-Key", c.platformKey)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, &Error{Status: http.StatusServiceUnavailable, Message: "a Central de Clientes não respondeu"}
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		_ = resp.Body.Close()
	}()
	switch resp.StatusCode {
	case http.StatusOK:
		var out RespostaLigar
		_ = json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&out)
		return &out, nil
	case http.StatusConflict:
		var corpo struct {
			Cliente string `json:"cliente"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&corpo)
		if corpo.Cliente == "" {
			// Sem o nome, a frase não pode sair com aspas vazias.
			return nil, &Error{Status: http.StatusConflict, Message: "Outro cliente do hub já usa este cliente do E-monitor e coleta dele. Fale com um admin."}
		}
		return nil, &Error{Status: http.StatusConflict, Message: fmt.Sprintf(
			"O cliente %q do hub já usa este cliente do E-monitor e coleta dele. Fale com um admin.", corpo.Cliente)}
	/* 404 e 401 continuam 503 ("não deu agora") para quem chama, mas com frase
	   própria: nenhum dos dois se resolve apertando de novo. 404 é o hub sem a
	   rota (falta deploy lá); 401 é a chave recusada. */
	case http.StatusNotFound:
		return nil, &Error{Status: http.StatusServiceUnavailable,
			Message: "o hub ainda não foi atualizado para ligar clientes — avise o suporte"}
	case http.StatusUnauthorized:
		return nil, &Error{Status: http.StatusServiceUnavailable,
			Message: "a chave do hub foi recusada — avise o suporte"}
	default:
		return nil, &Error{Status: http.StatusServiceUnavailable,
			Message: fmt.Sprintf("a Central de Clientes respondeu %d", resp.StatusCode)}
	}
}
