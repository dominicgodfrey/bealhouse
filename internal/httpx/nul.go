package httpx

import (
	"net/http"
	"reflect"
	"strings"
)

// A NUL is the one character Postgres will not store in text (P7-SERVER-1).
//
// A percent-encoded address can carry one, and so can a JSON string, and
// whatever reached a query with one in it failed there as SQLSTATE 22021 —
// which serverError reports as a 500 and logs at error level. Nobody types one,
// so the visitor this matters for is a script, and what it cost was the owner's
// error report filling with "something went wrong" on demand. Refused at the
// edge instead, with the answer each surface already gives for the same thing:
// an address that names nothing, a body that cannot be read.

// nulIsNotAnAddress answers 404 for an address with a NUL in it. No room,
// booking, page or photograph is named with one, so it names nothing.
func nulIsNotAnAddress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.IndexByte(r.URL.Path, 0) < 0 {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such endpoint"})
			return
		}
		http.NotFound(w, r)
	})
}

// holdsNUL reports whether any string reachable from a decoded body has a NUL
// in it: a field, an element, a map's key or value, behind any pointer.
func holdsNUL(v any) bool {
	return nulIn(reflect.ValueOf(v))
}

func nulIn(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.String:
		return strings.IndexByte(v.String(), 0) >= 0
	case reflect.Pointer, reflect.Interface:
		return !v.IsNil() && nulIn(v.Elem())
	case reflect.Struct:
		for i := range v.NumField() {
			if nulIn(v.Field(i)) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if nulIn(v.Index(i)) {
				return true
			}
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			if nulIn(it.Key()) || nulIn(it.Value()) {
				return true
			}
		}
	}
	return false
}
