package api

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

type IsolatedFilesOptions struct {
	Attachments       *AttachmentOptions
	Certificates      *CertificateOptions
	CertificateOrigin string
	AppOrigins        []string
}

func IsolatedFilesHost(app http.Handler, o IsolatedFilesOptions) (http.Handler, error) {
	type binding struct {
		origin  *url.URL
		prefix  string
		handler http.Handler
	}
	var bindings []binding
	add := func(raw, prefix string, handler http.Handler) error {
		if raw == "" {
			return nil
		}
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || strings.HasSuffix(u.Hostname(), ".") || u.Host != strings.ToLower(u.Host) || strings.ContainsAny(raw, "\r\n\t *") {
			return errors.New("file delivery requires a canonical isolated HTTPS origin")
		}
		for _, rawApp := range o.AppOrigins {
			origin, err := url.Parse(rawApp)
			if err != nil || strings.EqualFold(strings.TrimSuffix(origin.Hostname(), "."), u.Hostname()) {
				return errors.New("file delivery origin overlaps an application origin")
			}
		}
		for _, other := range bindings {
			if strings.EqualFold(other.origin.Hostname(), u.Hostname()) && other.origin.Host != u.Host {
				return errors.New("file delivery origins disagree on the same hostname")
			}
		}
		bindings = append(bindings, binding{u, prefix, handler})
		return nil
	}
	if o.Attachments != nil && o.Attachments.Service != nil {
		if err := add(o.Attachments.Service.FilesOrigin(), "/v1/downloads/", o.Attachments.FilesHandler()); err != nil {
			return nil, err
		}
	}
	if err := add(o.CertificateOrigin, "/v1/certificate-files/", CertificateFilesHandler(o.Certificates)); err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hostname := strings.TrimSuffix((&url.URL{Host: r.Host}).Hostname(), ".")
		isolated := false
		for _, route := range bindings {
			if !strings.EqualFold(hostname, route.origin.Hostname()) {
				continue
			}
			isolated = true
			if strings.EqualFold(r.Host, route.origin.Host) && strings.HasPrefix(r.URL.Path, route.prefix) && r.URL.RawPath == "" {
				route.handler.ServeHTTP(w, r)
				return
			}
		}
		// Financial downloads use UUIDs on the application host; attachment grants do not.
		attachmentPath := strings.HasPrefix(r.URL.Path, "/v1/downloads/") && !purchaseID(strings.TrimPrefix(r.URL.Path, "/v1/downloads/"))
		if isolated || attachmentPath || strings.HasPrefix(r.URL.Path, "/v1/certificate-files/") {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.NotFound(w, r)
			return
		}
		app.ServeHTTP(w, r)
	}), nil
}
