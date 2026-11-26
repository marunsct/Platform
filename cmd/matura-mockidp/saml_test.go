// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"compress/flate"
	"crypto/x509"
	"encoding/base64"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/beevik/etree"
	dsig "github.com/russellhaering/goxmldsig"
)

const testRequest = `<samlp:AuthnRequest xmlns:samlp="urn:oasis:names:tc:SAML:2.0:protocol" xmlns:saml="urn:oasis:names:tc:SAML:2.0:assertion"
	ID="ID_42" Version="2.0" IssueInstant="2026-01-01T00:00:00Z" AssertionConsumerServiceURL="https://sp.test/acs">
	<saml:Issuer>https://sp.test</saml:Issuer></samlp:AuthnRequest>`

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

// input returns the value of a hidden form field of the page.
func input(t *testing.T, page, name string) string {
	t.Helper()
	m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no %s in %s", name, page)
	}
	return html.UnescapeString(m[1])
}

func TestSAMLSignOn(t *testing.T) {
	srv := httptest.NewUnstartedServer(nil)
	p, err := New("http://"+srv.Listener.Addr().String(), []Person{
		{Sub: "s1", Email: "ana@acme.test", Name: "Ana Example Lopez", Groups: []string{"engineering", "admins"}},
		{Sub: "s2", Email: "bo@acme.test", Name: "Bo"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = p.Handler()
	srv.Start()
	defer srv.Close()

	// what a service provider learns from the metadata
	_, body := get(t, srv.URL+"/saml/metadata")
	md := etree.NewDocument()
	if err := md.ReadFromString(body); err != nil {
		t.Fatal(err)
	}
	if got := md.Root().SelectAttrValue("entityID", ""); got != p.EntityID() {
		t.Fatalf("entity id: %q", got)
	}
	der, err := base64.StdEncoding.DecodeString(md.FindElement("//X509Certificate").Text())
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range md.FindElements("//SingleSignOnService") {
		if s.SelectAttrValue("Location", "") != p.Issuer+"/saml/sso" {
			t.Fatalf("sign-on location: %v", s.Attr)
		}
	}
	validator := dsig.NewDefaultValidationContext(&dsig.MemoryX509CertificateStore{Roots: []*x509.Certificate{cert}})

	// check validates both signatures and returns the signed assertion's content.
	check := func(t *testing.T, encoded, email string) {
		t.Helper()
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}
		doc := etree.NewDocument()
		if err := doc.ReadFromBytes(raw); err != nil {
			t.Fatal(err)
		}
		res := doc.Root()
		if res.SelectAttrValue("InResponseTo", "") != "ID_42" || res.SelectAttrValue("Destination", "") != "https://sp.test/acs" ||
			res.ChildElements()[1].Tag != "Signature" {
			t.Fatalf("response: %s", raw)
		}
		if _, err := validator.Validate(res.Copy()); err != nil {
			t.Fatalf("response signature: %v", err)
		}
		assertion := res.SelectElement("Assertion")
		if assertion.ChildElements()[1].Tag != "Signature" {
			t.Fatalf("the signature goes after the issuer: %s", raw)
		}
		signed, err := validator.Validate(assertion.Copy())
		if err != nil {
			t.Fatalf("assertion signature: %v", err)
		}
		if got := signed.FindElement("./Subject/NameID").Text(); got != email {
			t.Fatalf("name id %q", got)
		}
		if signed.FindElement(".//Audience").Text() != "https://sp.test" ||
			signed.FindElement(".//SubjectConfirmationData").SelectAttrValue("Recipient", "") != "https://sp.test/acs" ||
			signed.FindElement(".//SubjectConfirmationData").SelectAttrValue("InResponseTo", "") != "ID_42" {
			t.Fatalf("assertion: %s", raw)
		}
		// any change to what was signed is noticed
		forged := etree.NewDocument()
		if err := forged.ReadFromString(strings.ReplaceAll(string(raw), email, "ceo@globex.test")); err != nil {
			t.Fatal(err)
		}
		if _, err := validator.Validate(forged.Root().SelectElement("Assertion").Copy()); err == nil {
			t.Fatal("a forged assertion validates")
		}
	}

	// redirect binding: deflated, in the query
	var deflated bytes.Buffer
	w, _ := flate.NewWriter(&deflated, flate.DefaultCompression)
	_, _ = w.Write([]byte(testRequest))
	_ = w.Close()
	q := url.Values{"SAMLRequest": {base64.StdEncoding.EncodeToString(deflated.Bytes())}, "RelayState": {`a"<b>`},
		"login_hint": {"ana@acme.test"}}
	code, page := get(t, srv.URL+"/saml/sso?"+q.Encode())
	if code != 200 || !strings.Contains(page, `action="https://sp.test/acs"`) || input(t, page, "RelayState") != `a"<b>` {
		t.Fatalf("redirect binding: %d %s", code, page)
	}
	check(t, input(t, page, "SAMLResponse"), "ana@acme.test")
	raw, _ := base64.StdEncoding.DecodeString(input(t, page, "SAMLResponse"))
	for _, want := range []string{`Name="firstName"`, ">Ana<", ">Example Lopez<", ">admins<", ">engineering<"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("attributes lack %s", want)
		}
	}

	post := func(form url.Values) (int, string) {
		res, err := http.PostForm(srv.URL+"/saml/sso", form)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}
	// POST binding: not deflated; without a hint the first person
	plain := base64.StdEncoding.EncodeToString([]byte(testRequest))
	code, page = post(url.Values{"SAMLRequest": {plain}})
	if code != 200 {
		t.Fatalf("post binding: %d %s", code, page)
	}
	check(t, input(t, page, "SAMLResponse"), "ana@acme.test")

	// the pick list carries the request through, in either encoding
	p.Choose = true
	for _, first := range []string{"post", "redirect"} {
		if first == "post" {
			_, page = post(url.Values{"SAMLRequest": {plain}})
		} else {
			_, page = get(t, srv.URL+"/saml/sso?"+url.Values{"SAMLRequest": q["SAMLRequest"]}.Encode())
		}
		form := url.Values{"login_hint": {"bo@acme.test"}}
		for _, m := range regexp.MustCompile(`name="(SAMLRequest|RelayState|encoding)" value="([^"]*)"`).FindAllStringSubmatch(page, -1) {
			form.Set(m[1], html.UnescapeString(m[2]))
		}
		code, page = post(form)
		if code != 200 {
			t.Fatalf("%s binding after the pick list: %d %s", first, code, page)
		}
		check(t, input(t, page, "SAMLResponse"), "bo@acme.test")
	}
	p.Choose = false

	for name, form := range map[string]url.Values{
		"no request":   {},
		"not base64":   {"SAMLRequest": {"%%%"}},
		"not XML":      {"SAMLRequest": {base64.StdEncoding.EncodeToString([]byte("hello"))}},
		"no ACS":       {"SAMLRequest": {base64.StdEncoding.EncodeToString([]byte(strings.Replace(testRequest, "https://sp.test/acs", "", 1)))}},
		"script ACS":   {"SAMLRequest": {base64.StdEncoding.EncodeToString([]byte(strings.Replace(testRequest, "https://sp.test/acs", "javascript:alert(1)", 1)))}},
		"nobody there": {"SAMLRequest": {plain}, "login_hint": {"zed@acme.test"}},
	} {
		if code, _ := post(form); code < 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
}
