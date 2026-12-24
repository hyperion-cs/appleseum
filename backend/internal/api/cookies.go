package api

import (
	"net/http"
	"time"
)

const (
	SessionCookie        = "__Host-appleseum"
	SubpathSessionCookie = "__Secure-appleseum"
)

func SessionCookieName(urlPrefix string) string {
	if urlPrefix != "" {
		return SubpathSessionCookie
	}
	return SessionCookie
}

func SetSessionCookie(w http.ResponseWriter, token string, now time.Time, lifetime time.Duration) {
	SetSessionCookieForPrefix(w, "", token, now, lifetime, true)
}

func SetSessionCookieForPrefix(w http.ResponseWriter, urlPrefix, token string, now time.Time, lifetime time.Duration, persistent bool) {
	path := "/"
	if urlPrefix != "" {
		path = urlPrefix
	}
	cookie := &http.Cookie{
		Name:     SessionCookieName(urlPrefix),
		Value:    token,
		Path:     path,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	}
	if persistent {
		cookie.MaxAge = int(lifetime.Seconds())
		cookie.Expires = now.Add(lifetime)
	}
	http.SetCookie(w, cookie)
}

func ClearSessionCookie(w http.ResponseWriter) {
	ClearSessionCookieForPrefix(w, "")
}

func ClearSessionCookieForPrefix(w http.ResponseWriter, urlPrefix string) {
	path := "/"
	if urlPrefix != "" {
		path = urlPrefix
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName(urlPrefix),
		Path:     path,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
		Expires:  time.Unix(1, 0),
	})
}
