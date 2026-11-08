package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
)

const langCookie = "__Host-encaminha-lang"

// Messages that a redirect may carry in ?msg= are the keys that start with
// "msg_"; anything else in the query is ignored.
var translations = map[string]map[string]string{
	"pt-BR": {
		"lang": "pt-BR", "title": "encaminha", "language": "Idioma", "nav_notes": "Novidades",
		"notes_title": "Novidades", "notes_lede": "O que mudou em cada versão.",
		"lede":          "Um endereço de e-mail @%s para quem participa do %s.",
		"how":           "O endereço seuusuario@%s encaminha tudo o que chegar para o e-mail cadastrado na sua conta do %s. Ele só recebe: não dá para enviar e-mail como @%s.",
		"rules_title":   "Quem pode ter",
		"rules_lede":    "É um benefício para contas que já fazem parte da comunidade. A conta precisa ter:",
		"rules_active":  "Além disso, a conta precisa estar aprovada, com o e-mail confirmado, e não pode estar suspensa nem limitada pela moderação.",
		"steps_title":   "Como funciona",
		"step_1":        "Entre com sua conta do %s.",
		"step_2":        "Veja se a conta cumpre os critérios, ou o que falta.",
		"step_3":        "Confira o e-mail de destino e ative.",
		"step_4":        "Quando quiser, volte aqui e desligue.",
		"keep":          "Uma vez ativo, o encaminhamento continua mesmo que a conta deixe de cumprir algum critério. Ele termina se você desligar, ou se a conta for suspensa, limitada ou apagada. Se você trocar o e-mail da conta, o encaminhamento passa a ir para o novo em algumas horas.",
		"privacy":       "Fica guardado aqui: qual endereço é de qual conta e um registro do que foi feito (ativou, desligou), sem o seu e-mail. O e-mail fica só no servidor de e-mail, que precisa dele para encaminhar. Sua senha não passa por aqui.",
		"signin":        "Entrar com %s",
		"signed_in_as":  "Conectado como @%s.",
		"logout":        "Sair",
		"active_title":  "Seu encaminhamento está ativo",
		"active_line":   "Os e-mails enviados para %s vão para %s.",
		"stale":         "O e-mail da sua conta mudou: o encaminhamento passa para o novo e-mail em algumas horas.",
		"legacy":        "O endereço antigo %s continua entregando até %s.",
		"off_button":    "Desligar o encaminhamento",
		"off_note":      "Desligar apaga o endereço na hora (os antigos também). Para ativar de novo depois, a conta precisa cumprir os critérios.",
		"checks_title":  "Critérios",
		"not_yet":       "Ainda não dá para ativar. Quando a conta cumprir tudo, volte aqui.",
		"confirm_title": "Ativar o encaminhamento",
		"confirm_line":  "Os e-mails enviados para %s vão para %s.",
		"confirm_q":     "Esse é o e-mail correto?",
		"confirm_yes":   "Sim, ativar",
		"confirm_no":    "Não é esse? Troque o e-mail da conta em",
		"confirm_no2":   "e volte aqui depois de confirmar o novo.",
		"edit_account":  "Conta, no %s",
		"lbl_age":       "Conta com mais de %d dias", "lbl_avatar": "Foto de perfil que não é a padrão", "lbl_bio": "Bio preenchida",
		"lbl_fields_one": "Pelo menos %d metadado no perfil", "lbl_fields": "Pelo menos %d metadados no perfil",
		"lbl_followers": "Pelo menos %d seguidores", "lbl_posts": "Pelo menos %d posts",
		"miss_age": "a conta completa %d dias em %s", "miss_one": "falta 1", "miss_many": "faltam %d",
		"miss_avatar": "troque a foto padrão em Editar perfil", "miss_bio": "escreva algo sobre você em Editar perfil",
		"ok": "ok", "missing": "falta",
		"addr_reserved":     "O endereço %s é reservado e não pode ser usado.",
		"addr_taken":        "O endereço %s já existe no servidor de e-mail do %s, então não dá para criar o encaminhamento.",
		"addr_invalid":      "Seu nome de usuário não forma um endereço de e-mail válido.",
		"bad_target":        "O e-mail da sua conta não pode receber o encaminhamento: é um endereço do próprio %s ou de um domínio que não aceitamos. Troque o e-mail da conta e volte.",
		"blocked_suspended": "Esta conta está suspensa.", "blocked_disabled": "Esta conta está desativada.",
		"blocked_silenced":    "Contas limitadas pela moderação não têm o encaminhamento.",
		"blocked_unapproved":  "Esta conta ainda não foi aprovada.",
		"blocked_unconfirmed": "Confirme o e-mail da conta primeiro.",
		"blocked_remote":      "Só contas do próprio servidor.", "blocked_no_email": "A conta não tem e-mail.",
		"msg_on": "Pronto: o encaminhamento está ativo.", "msg_off": "O encaminhamento foi desligado.",
		"msg_email_changed": "O e-mail da conta mudou. Confira o novo e-mail abaixo.",
		"msg_criteria":      "A conta ainda não cumpre todos os critérios.",
		"msg_taken":         "Esse endereço já existe no servidor de e-mail.",
		"msg_reserved":      "Esse endereço é reservado.",
		"msg_invalid":       "Seu nome de usuário não forma um endereço de e-mail válido.",
		"msg_bad_target":    "O e-mail da conta não pode receber o encaminhamento.",
		"msg_blocked":       "Esta conta não pode ter o encaminhamento.",
		"msg_instance":      "O %s não respondeu como esperado. Tente de novo daqui a pouco.",
		"msg_unavailable":   "Indisponível no momento. Tente de novo daqui a pouco.",
		"msg_expired":       "A página expirou. Tente de novo.",
		"msg_logged_out":    "Você saiu.",
		"error_title":       "Algo deu errado", "home": "Voltar", "source": "código",
		"kicker": "bolha.io · e-mail", "hero": "Seu e-mail", "part_of": "parte da",
		"error_expired":     "Esta página expirou. Entre de novo.",
		"error_bad_request": "Não deu para ler o pedido.",
		"error_instance":    "O servidor não respondeu como esperado. Tente de novo daqui a pouco.",
		"error_unavailable": "Indisponível no momento. Tente de novo daqui a pouco.",
		"error_denied":      "Você não autorizou o acesso no servidor.",
	},
	"en": {
		"lang": "en", "title": "encaminha", "language": "Language", "nav_notes": "Release notes",
		"notes_title": "Release notes", "notes_lede": "What changed in each version.",
		"lede":          "An @%s e-mail address for the people of %s.",
		"how":           "The address yourusername@%s forwards everything it receives to the e-mail of your %s account. It only receives: you can't send e-mail as @%s.",
		"rules_title":   "Who can have one",
		"rules_lede":    "It is for accounts that are already part of the community. The account needs:",
		"rules_active":  "The account must also be approved, with a confirmed e-mail, and not suspended or limited by the moderators.",
		"steps_title":   "How it works",
		"step_1":        "Sign in with your %s account.",
		"step_2":        "See whether the account meets the criteria, or what is missing.",
		"step_3":        "Check the destination e-mail and turn it on.",
		"step_4":        "Whenever you want, come back and turn it off.",
		"keep":          "Once on, the forward stays on even if the account stops meeting a criterion. It ends when you turn it off, or when the account is suspended, limited or deleted. If you change the account's e-mail, the forward follows the new one within a few hours.",
		"privacy":       "Kept here: which address belongs to which account, and a log of what was done (turned on, turned off), without your e-mail. The e-mail is only on the mail server, which needs it to forward. Your password doesn't go through here.",
		"signin":        "Sign in with %s",
		"signed_in_as":  "Signed in as @%s.",
		"logout":        "Sign out",
		"active_title":  "Your forward is on",
		"active_line":   "Mail sent to %s goes to %s.",
		"stale":         "Your account's e-mail changed: the forward moves to the new e-mail within a few hours.",
		"legacy":        "The old address %s keeps delivering until %s.",
		"off_button":    "Turn the forward off",
		"off_note":      "Turning it off removes the address at once (old ones too). To turn it on again later, the account must meet the criteria.",
		"checks_title":  "Criteria",
		"not_yet":       "It can't be turned on yet. Come back when the account meets everything.",
		"confirm_title": "Turn the forward on",
		"confirm_line":  "Mail sent to %s will go to %s.",
		"confirm_q":     "Is this the right e-mail?",
		"confirm_yes":   "Yes, turn it on",
		"confirm_no":    "Not this one? Change the account's e-mail in",
		"confirm_no2":   "and come back after confirming the new one.",
		"edit_account":  "Account, on %s",
		"lbl_age":       "Account older than %d days", "lbl_avatar": "A profile picture that isn't the default", "lbl_bio": "A bio",
		"lbl_fields_one": "At least %d profile metadata field", "lbl_fields": "At least %d profile metadata fields",
		"lbl_followers": "At least %d followers", "lbl_posts": "At least %d posts",
		"miss_age": "the account turns %d days old on %s", "miss_one": "1 to go", "miss_many": "%d to go",
		"miss_avatar": "change the default picture in Edit profile", "miss_bio": "write something about you in Edit profile",
		"ok": "ok", "missing": "missing",
		"addr_reserved":     "The address %s is reserved and can't be used.",
		"addr_taken":        "The address %s already exists on the mail server of %s, so the forward can't be created.",
		"addr_invalid":      "Your username doesn't make a valid e-mail address.",
		"bad_target":        "Your account's e-mail can't receive the forward: it is an address of %s itself or of a domain we don't accept. Change the account's e-mail and come back.",
		"blocked_suspended": "This account is suspended.", "blocked_disabled": "This account is disabled.",
		"blocked_silenced":    "Accounts limited by the moderators can't have the forward.",
		"blocked_unapproved":  "This account isn't approved yet.",
		"blocked_unconfirmed": "Confirm the account's e-mail first.",
		"blocked_remote":      "Only accounts of this server.", "blocked_no_email": "The account has no e-mail.",
		"msg_on": "Done: the forward is on.", "msg_off": "The forward is off.",
		"msg_email_changed": "The account's e-mail changed. Check the new e-mail below.",
		"msg_criteria":      "The account doesn't meet every criterion yet.",
		"msg_taken":         "This address already exists on the mail server.",
		"msg_reserved":      "This address is reserved.",
		"msg_invalid":       "Your username doesn't make a valid e-mail address.",
		"msg_bad_target":    "The account's e-mail can't receive the forward.",
		"msg_blocked":       "This account can't have the forward.",
		"msg_instance":      "%s didn't answer as expected. Try again in a moment.",
		"msg_unavailable":   "Temporarily unavailable. Try again in a moment.",
		"msg_expired":       "The page expired. Try again.",
		"msg_logged_out":    "You are signed out.",
		"error_title":       "Something went wrong", "home": "Back", "source": "source code",
		"kicker": "bolha.io · e-mail", "hero": "Your e-mail", "part_of": "part of",
		"error_expired":     "This page expired. Sign in again.",
		"error_bad_request": "The request could not be read.",
		"error_instance":    "The server didn't answer as expected. Try again in a moment.",
		"error_unavailable": "Temporarily unavailable. Try again in a moment.",
		"error_denied":      "You didn't allow access on the server.",
	},
}

func strs(lang string) map[string]string {
	if t, ok := translations[lang]; ok {
		return t
	}
	return translations["en"]
}

// tr formats a translated string (also a template function).
func tr(t map[string]string, key string, args ...any) string {
	s, ok := t[key]
	if !ok {
		return key
	}
	if len(args) == 0 {
		return s
	}
	return fmt.Sprintf(s, args...)
}

func normalize(lang string) string {
	lang = strings.ToLower(strings.TrimSpace(lang))
	if strings.HasPrefix(lang, "pt") {
		return "pt-BR"
	}
	if strings.HasPrefix(lang, "en") {
		return "en"
	}
	return ""
}

// language picks ?lang=, then the cookie, then the browser's languages, then the configured default.
func language(r *http.Request, fallback string) string {
	if q := normalize(r.URL.Query().Get("lang")); q != "" {
		return q
	}
	if c, err := r.Cookie(langCookie); err == nil {
		if l := normalize(c.Value); l != "" {
			return l
		}
	}
	for part := range strings.SplitSeq(r.Header.Get("Accept-Language"), ",") {
		if l := normalize(strings.SplitN(part, ";", 2)[0]); l != "" {
			return l
		}
	}
	if l := normalize(fallback); l != "" {
		return l
	}
	return "en"
}

func setLanguage(w http.ResponseWriter, value string) {
	if l := normalize(value); l != "" && slices.Contains([]string{"en", "pt-BR"}, l) {
		http.SetCookie(w, &http.Cookie{Name: langCookie, Value: l, Path: "/", MaxAge: 31536000, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	}
}

// dateFormat shows a date the way each language writes it.
func dateFormat(lang string) string {
	if lang == "pt-BR" {
		return "02/01/2006"
	}
	return "2006-01-02"
}
