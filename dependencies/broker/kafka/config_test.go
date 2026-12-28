package kafka

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/IBM/sarama"
)

func parse(t *testing.T, address string) *url.URL {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// authority writes the certificate of a new authority into a file, and returns the file and a certificate for 127.0.0.1
// that the authority has signed.
func authority(t *testing.T) (string, tls.Certificate) {
	t.Helper()
	sign := func(template, parent *x509.Certificate, key, by *ecdsa.PrivateKey) []byte {
		der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, by)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	newKey := func() *ecdsa.PrivateKey {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "authority"}, NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "broker"}, NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	caKey, leafKey := newKey(), newKey()

	file := filepath.Join(t.TempDir(), "ca.crt")
	block := &pem.Block{Type: "CERTIFICATE", Bytes: sign(ca, ca, caKey, caKey)}
	if err := os.WriteFile(file, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return file, tls.Certificate{Certificate: [][]byte{sign(leaf, ca, leafKey, caKey)}, PrivateKey: leafKey}
}

func TestConfig(t *testing.T) {
	file, _ := authority(t)

	addrs, config, err := Config(parse(t, "kafka://b1:9092,b2:9092/events"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(addrs, []string{"b1:9092", "b2:9092"}) {
		t.Errorf("addresses: %v", addrs)
	}
	if config.Version != sarama.V2_0_0_0 || config.Net.SASL.Enable || config.Net.TLS.Enable {
		t.Errorf("a URL without parameters: version %v, SASL %v, TLS %v", config.Version, config.Net.SASL.Enable, config.Net.TLS.Enable)
	}

	_, config, err = Config(parse(t, "kafka://app:p%40ss@b1:9092?v=3.9.0&tls=true&ca="+url.QueryEscape(file)))
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Validate(); err != nil {
		t.Error(err)
	}
	if sasl := config.Net.SASL; config.Version != sarama.V3_9_0_0 || !sasl.Enable || sasl.User != "app" || sasl.Password != "p@ss" {
		t.Errorf("version %v, user %q", config.Version, sasl.User)
	}
	if !config.Net.TLS.Enable || config.Net.TLS.Config.RootCAs == nil || config.Net.TLS.Config.MinVersion != tls.VersionTLS12 {
		t.Errorf("TLS: %+v", config.Net.TLS)
	}

	// Without ca the authorities of the system count.
	_, config, err = Config(parse(t, "kafka://b1:9092?tls=true"))
	if err != nil {
		t.Fatal(err)
	}
	if !config.Net.TLS.Enable || config.Net.TLS.Config.RootCAs != nil {
		t.Errorf("TLS without ca: %+v", config.Net.TLS)
	}
}

func TestConfigDemands(t *testing.T) {
	// A URL that asks for nothing has what the client library has.
	_, config, err := Config(parse(t, "kafka://b1:9092"))
	if err != nil {
		t.Fatal(err)
	}
	usual := sarama.NewConfig()
	if config.Producer.RequiredAcks != sarama.WaitForLocal || config.Producer.Idempotent || config.Net.ReadTimeout != usual.Net.ReadTimeout ||
		config.Net.MaxOpenRequests != usual.Net.MaxOpenRequests || config.Producer.MaxMessageBytes != usual.Producer.MaxMessageBytes {
		t.Errorf("without parameters: %+v", config.Producer)
	}

	for query, acks := range map[string]sarama.RequiredAcks{
		"acks=all": sarama.WaitForAll, "acks=1": sarama.WaitForLocal, "acks=0": sarama.NoResponse,
		"idempotent=true": sarama.WaitForAll, "idempotent=true&acks=all": sarama.WaitForAll, "idempotent=false&acks=1": sarama.WaitForLocal,
	} {
		_, config, err := Config(parse(t, "kafka://b1:9092?"+query))
		if err != nil {
			t.Fatal(err)
		}
		if err := config.Validate(); err != nil {
			t.Errorf("%s: %v", query, err)
		}
		if config.Producer.RequiredAcks != acks || config.Producer.Idempotent != strings.Contains(query, "idempotent=true") {
			t.Errorf("%s: acks %d, idempotent %v", query, config.Producer.RequiredAcks, config.Producer.Idempotent)
		}
	}

	_, config, err = Config(parse(t, "kafka://b1:9092?maxMessageBytes=3145728&timeout=5s"))
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Validate(); err != nil {
		t.Error(err)
	}
	if config.Producer.MaxMessageBytes != 3<<20 || config.Consumer.Fetch.Default != 3<<20 {
		t.Errorf("the largest message: %d, fetched at once: %d", config.Producer.MaxMessageBytes, config.Consumer.Fetch.Default)
	}
	for name, d := range map[string]time.Duration{
		"dial": config.Net.DialTimeout, "read": config.Net.ReadTimeout, "write": config.Net.WriteTimeout,
		"publish": config.Producer.Timeout, "admin": config.Admin.Timeout,
	} {
		if d != 5*time.Second {
			t.Errorf("%s: %s", name, d)
		}
	}
}

func TestConfigErrors(t *testing.T) {
	file, _ := authority(t)
	empty := filepath.Join(t.TempDir(), "empty.crt")
	if err := os.WriteFile(empty, []byte("no certificate"), 0o600); err != nil {
		t.Fatal(err)
	}

	for want, query := range map[string]string{
		`version "three"`:             "v=three",
		"ca needs tls=true":           "ca=" + url.QueryEscape(file),
		"no such file":                "tls=true&ca=/does/not/exist.crt",
		"no certificate in " + empty:  "tls=true&ca=" + url.QueryEscape(empty),
		`acks "2"`:                    "acks=2",
		"idempotent needs acks=all":   "idempotent=true&acks=1",
		`maxMessageBytes "3MB"`:       "maxMessageBytes=3MB",
		`maxMessageBytes "-1"`:        "maxMessageBytes=-1",
		`maxMessageBytes "104857600"`: "maxMessageBytes=104857600",
		`timeout "5"`:                 "timeout=5",
		`timeout "0s"`:                "timeout=0s",
	} {
		_, _, err := Config(parse(t, "kafka://app:secret-1@b1:9092?"+query))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", query, err, want)
		} else if strings.Contains(err.Error(), "secret-1") {
			t.Errorf("%s: the error has the password in it: %v", query, err)
		}
	}
}

// Both clients of the broker, the one that publishes and the one of a subscription, are made with the URL.
func TestBrokerTrustsItsAuthority(t *testing.T) {
	file, certificate := authority(t)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}})
	if err != nil {
		t.Fatal(err)
	}
	server := sarama.NewMockBrokerListener(t, 1, listener)
	defer server.Close()
	server.SetHandlerByMap(map[string]sarama.MockResponse{
		// 3 is Metadata, which the mock would leave out, and 18 is ApiVersions.
		"ApiVersionsRequest": sarama.NewMockApiVersionsResponse(t).SetApiKeys([]sarama.ApiVersionsResponseKey{
			{ApiKey: 3, MaxVersion: 7}, {ApiKey: 18, MaxVersion: 3},
		}),
		"MetadataRequest": sarama.NewMockMetadataResponse(t).SetBroker(listener.Addr().String(), 1).SetController(1).
			SetLeader("events", 0, 1),
	})

	address := "kafka://" + listener.Addr().String() + "/events?tls=true"
	if err := (&kafkaBroker{}).Init(t.Context(), parse(t, address)); err == nil || !strings.Contains(err.Error(), "x509") {
		t.Errorf("a broker whose authority the system does not know: %v", err)
	}

	k := &kafkaBroker{}
	if err := k.Init(t.Context(), parse(t, address+"&ca="+url.QueryEscape(file))); err != nil {
		t.Fatal(err)
	}
	r := newReader(t.Context(), k.opts.addr, []string{"events"}, "readers", k.readerConfig(), 0)
	if member, err := r.join(); err != nil {
		t.Errorf("the client of a subscription: %v", err)
	} else if err := member.Close(); err != nil {
		t.Error(err)
	}

	one, other := k.clientConfig(), k.clientConfig()
	one.Consumer.Offsets.Initial = sarama.OffsetOldest
	if other.Consumer.Offsets.Initial == sarama.OffsetOldest || one.MetricRegistry == other.MetricRegistry {
		t.Error("two clients share a configuration")
	}

	if err := k.Close(t.Context()); err != nil {
		t.Error(err)
	}
}
