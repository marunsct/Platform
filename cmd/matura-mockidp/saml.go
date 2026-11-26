// SPDX-License-Identifier: Apache-2.0

// The mock's SAML 2.0 side: metadata at /saml/metadata and single sign-on at /saml/sso (HTTP-Redirect and HTTP-POST
// bindings), answered with a signed response in an auto-submitted form (HTTP-POST binding). XML is signed by
// github.com/russellhaering/goxmldsig with the provider's RSA key and a certificate made at start. As for OIDC, it
// trusts whoever asks: any service provider and assertion consumer URL, and no signature on the request.

package main

import (
	"bytes"
	"compress/flate"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"html/template"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/beevik/etree"
	dsig "github.com/russellhaering/goxmldsig"
)

const (
	nsProtocol  = "urn:oasis:names:tc:SAML:2.0:protocol"
	nsAssertion = "urn:oasis:names:tc:SAML:2.0:assertion"
	nsMetadata  = "urn:oasis:names:tc:SAML:2.0:metadata"

	bindingRedirect  = "urn:oasis:names:tc:SAML:2.0:bindings:HTTP-Redirect"
	bindingPost      = "urn:oasis:names:tc:SAML:2.0:bindings:HTTP-POST"
	nameIDEmail      = "urn:oasis:names:tc:SAML:1.1:nameid-format:emailAddress"
	maxAuthnRequest  = 64 << 10
	samlTimeLayout   = "2006-01-02T15:04:05Z"
	samlMetadataPath = "/saml/metadata"
)

// EntityID is the provider's SAML entity id.
func (p *Provider) EntityID() string { return p.Issuer + samlMetadataPath }

// certificate makes the self-signed certificate of the signing key, which metadata publishes.
func (p *Provider) certificate() ([]byte, error) {
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "matura-mockidp"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(1, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature}
	return x509.CreateCertificate(rand.Reader, tmpl, tmpl, &p.key.PublicKey, p.key)
}

func writeXML(w http.ResponseWriter, contentType string, doc *etree.Document) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = doc.WriteTo(w)
}

func (p *Provider) samlMetadata(w http.ResponseWriter, _ *http.Request) {
	doc := etree.NewDocument()
	root := doc.CreateElement("md:EntityDescriptor")
	root.CreateAttr("xmlns:md", nsMetadata)
	root.CreateAttr("xmlns:ds", dsig.Namespace)
	root.CreateAttr("entityID", p.EntityID())
	idp := root.CreateElement("md:IDPSSODescriptor")
	idp.CreateAttr("protocolSupportEnumeration", nsProtocol)
	idp.CreateAttr("WantAuthnRequestsSigned", "false")
	key := idp.CreateElement("md:KeyDescriptor")
	key.CreateAttr("use", "signing")
	key.CreateElement("ds:KeyInfo").CreateElement("ds:X509Data").CreateElement("ds:X509Certificate").
		SetText(base64.StdEncoding.EncodeToString(p.cert))
	idp.CreateElement("md:NameIDFormat").SetText(nameIDEmail)
	for _, binding := range []string{bindingRedirect, bindingPost} {
		s := idp.CreateElement("md:SingleSignOnService")
		s.CreateAttr("Binding", binding)
		s.CreateAttr("Location", p.Issuer+"/saml/sso")
	}
	writeXML(w, "application/samlmetadata+xml", doc)
}

type authnRequest struct {
	XMLName xml.Name `xml:"urn:oasis:names:tc:SAML:2.0:protocol AuthnRequest"`
	ID      string   `xml:"ID,attr"`
	ACS     string   `xml:"AssertionConsumerServiceURL,attr"`
	Issuer  string   `xml:"urn:oasis:names:tc:SAML:2.0:assertion Issuer"`
	// Subject is who the service provider expects, when it sends a login hint.
	Subject string `xml:"urn:oasis:names:tc:SAML:2.0:assertion Subject>NameID"`
}

// readAuthnRequest decodes SAMLRequest: base64, and for the redirect binding (GET) deflated.
func readAuthnRequest(value string, deflated bool) (authnRequest, error) {
	var req authnRequest
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return req, errors.New("SAMLRequest is not base64")
	}
	if deflated {
		raw, err = io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(raw)), maxAuthnRequest+1))
		if err != nil {
			return req, errors.New("SAMLRequest is not deflated")
		}
	}
	if len(raw) > maxAuthnRequest {
		return req, errors.New("SAMLRequest is too large")
	}
	if err := xml.Unmarshal(raw, &req); err != nil {
		return req, fmt.Errorf("SAMLRequest is not an AuthnRequest: %w", err)
	}
	u, err := url.Parse(req.ACS)
	if req.ID == "" || req.Issuer == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return req, errors.New("the AuthnRequest needs an ID, an Issuer and an http(s) AssertionConsumerServiceURL")
	}
	return req, nil
}

var postPage = template.Must(template.New("post").Parse(`<!doctype html><meta charset="utf-8"><title>Mock sign-in</title>
<body onload="document.forms[0].submit()"><form method="post" action="{{.ACS}}">
<input type="hidden" name="SAMLResponse" value="{{.Response}}">{{if .RelayState}}
<input type="hidden" name="RelayState" value="{{.RelayState}}">{{end}}
<noscript><button>Continue</button></noscript></form>`))

func (p *Provider) samlSSO(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2*maxAuthnRequest)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	// The pick list posts the request back as it came, saying how it was encoded.
	deflated := r.Method == http.MethodGet || r.PostForm.Get("encoding") == "deflate"
	req, err := readAuthnRequest(r.Form.Get("SAMLRequest"), deflated)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	hint := r.Form.Get("login_hint")
	if hint == "" {
		hint = req.Subject
	}
	if p.Choose && hint == "" {
		type kv struct{ K, V string }
		hidden := []kv{{"SAMLRequest", r.Form.Get("SAMLRequest")}, {"RelayState", r.Form.Get("RelayState")}}
		if deflated {
			hidden = append(hidden, kv{"encoding", "deflate"})
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = pickPage.Execute(w, map[string]any{"Hidden": hidden, "People": p.People})
		return
	}
	person, ok := p.person(hint)
	if !ok {
		http.Error(w, "no such person", http.StatusForbidden)
		return
	}
	response, err := p.samlResponse(req, person, time.Now())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = postPage.Execute(w, map[string]any{"ACS": req.ACS, "RelayState": r.Form.Get("RelayState"),
		"Response": base64.StdEncoding.EncodeToString(response)})
}

func samlID() string {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	return "_" + hex.EncodeToString(b)
}

// samlResponse builds the response to req for person: an assertion and the response around it, each signed.
func (p *Provider) samlResponse(req authnRequest, person Person, now time.Time) ([]byte, error) {
	now = now.UTC()
	instant, until := now.Format(samlTimeLayout), now.Add(p.TokenTTL).Format(samlTimeLayout)
	notBefore := now.Add(-time.Minute).Format(samlTimeLayout)

	a := etree.NewElement("saml:Assertion")
	a.CreateAttr("xmlns:saml", nsAssertion)
	a.CreateAttr("ID", samlID())
	a.CreateAttr("Version", "2.0")
	a.CreateAttr("IssueInstant", instant)
	a.CreateElement("saml:Issuer").SetText(p.EntityID())
	subject := a.CreateElement("saml:Subject")
	nameID := subject.CreateElement("saml:NameID")
	nameID.CreateAttr("Format", nameIDEmail)
	nameID.SetText(person.Email)
	confirmation := subject.CreateElement("saml:SubjectConfirmation")
	confirmation.CreateAttr("Method", "urn:oasis:names:tc:SAML:2.0:cm:bearer")
	data := confirmation.CreateElement("saml:SubjectConfirmationData")
	data.CreateAttr("InResponseTo", req.ID)
	data.CreateAttr("NotOnOrAfter", until)
	data.CreateAttr("Recipient", req.ACS)
	conditions := a.CreateElement("saml:Conditions")
	conditions.CreateAttr("NotBefore", notBefore)
	conditions.CreateAttr("NotOnOrAfter", until)
	conditions.CreateElement("saml:AudienceRestriction").CreateElement("saml:Audience").SetText(req.Issuer)
	statement := a.CreateElement("saml:AuthnStatement")
	statement.CreateAttr("AuthnInstant", instant)
	statement.CreateAttr("SessionIndex", samlID())
	statement.CreateElement("saml:AuthnContext").CreateElement("saml:AuthnContextClassRef").
		SetText("urn:oasis:names:tc:SAML:2.0:ac:classes:PasswordProtectedTransport")
	attributes := a.CreateElement("saml:AttributeStatement")
	attribute := func(name string, values ...string) {
		at := attributes.CreateElement("saml:Attribute")
		at.CreateAttr("Name", name)
		at.CreateAttr("NameFormat", "urn:oasis:names:tc:SAML:2.0:attrname-format:basic")
		for _, v := range values {
			at.CreateElement("saml:AttributeValue").SetText(v)
		}
	}
	// the names maturad maps by default
	first, last, _ := strings.Cut(person.Name, " ")
	attribute("email", person.Email)
	attribute("firstName", first)
	if last != "" {
		attribute("lastName", last)
	}
	if len(person.Groups) > 0 {
		attribute("groups", person.Groups...)
	}
	if err := p.signElement(a); err != nil {
		return nil, err
	}

	res := etree.NewElement("samlp:Response")
	res.CreateAttr("xmlns:samlp", nsProtocol)
	res.CreateAttr("xmlns:saml", nsAssertion)
	res.CreateAttr("ID", samlID())
	res.CreateAttr("Version", "2.0")
	res.CreateAttr("IssueInstant", instant)
	res.CreateAttr("Destination", req.ACS)
	res.CreateAttr("InResponseTo", req.ID)
	res.CreateElement("saml:Issuer").SetText(p.EntityID())
	res.CreateElement("samlp:Status").CreateElement("samlp:StatusCode").
		CreateAttr("Value", "urn:oasis:names:tc:SAML:2.0:status:Success")
	res.AddChild(a)
	if err := p.signElement(res); err != nil {
		return nil, err
	}
	doc := etree.NewDocument()
	doc.SetRoot(res)
	return doc.WriteToBytes()
}

// signElement adds an enveloped RSA-SHA256 signature to el, after its Issuer, where the SAML schema wants it.
func (p *Provider) signElement(el *etree.Element) error {
	ctx, err := dsig.NewSigningContext(p.key, [][]byte{p.cert})
	if err != nil {
		return err
	}
	ctx.Canonicalizer = dsig.MakeC14N10ExclusiveCanonicalizerWithPrefixList("")
	if err := ctx.SetSignatureMethod(dsig.RSASHA256SignatureMethod); err != nil {
		return err
	}
	signature, err := ctx.ConstructSignature(el, true)
	if err != nil {
		return fmt.Errorf("signing %s: %w", el.Tag, err)
	}
	issuer := el.SelectElement("Issuer")
	if issuer == nil {
		return fmt.Errorf("signing %s: it has no Issuer", el.Tag)
	}
	el.InsertChildAt(issuer.Index()+1, signature)
	return nil
}
