package kafka

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/IBM/sarama"
)

// Config returns the addresses and the client configuration that a Kafka URL describes:
//
//	kafka://user:password@b1:9092,b2:9092/default-topic?v=3.9.0&tls=true&ca=/etc/kafka/ca.crt
//
// The user and the password are for SASL PLAIN, v is the version of the protocol (2.0.0 by default), and tls=true
// encrypts the connection. ca names a PEM file with the authorities that may have signed the certificate of a broker, in
// place of those of the system; it needs tls=true.
//
// The broker of this package is made with it. A service that needs what [broker.MQ] does not have (the partition, offset,
// key and time of a message, or topics) makes a client of its own from the same URL:
//
//	addrs, config, err := kafka.Config(u)
//	config.Consumer.Offsets.Initial = sarama.OffsetOldest
//	client, err := sarama.NewClient(addrs, config)
//
// Each call returns a new configuration, which the caller may change.
func Config(u *url.URL) ([]string, *sarama.Config, error) {
	var addrs []string
	if u.Host != "" {
		addrs = strings.Split(u.Host, ",")
	}

	query := u.Query()
	config := sarama.NewConfig()
	config.Version = sarama.V2_0_0_0

	if version := query.Get("v"); version != "" {
		parsed, err := sarama.ParseKafkaVersion(version)
		if err != nil {
			return nil, nil, fmt.Errorf("kafka: version %q: %w", version, err)
		}
		config.Version = parsed
	}

	if password, _ := u.User.Password(); password != "" {
		config.Net.SASL.Enable = true
		config.Net.SASL.Handshake = true
		config.Net.SASL.User = u.User.Username()
		config.Net.SASL.Password = password
	}

	file, encrypted := query.Get("ca"), query.Get("tls") == "true"
	if file != "" && !encrypted {
		// The password would go over the network for everybody to read, and nobody who wrote ca expects that.
		return nil, nil, errors.New("kafka: ca needs tls=true")
	}

	if encrypted {
		config.Net.TLS.Enable = true
		config.Net.TLS.Config = &tls.Config{MinVersion: tls.VersionTLS12}
	}

	if file != "" {
		pem, err := os.ReadFile(file)
		if err != nil {
			return nil, nil, fmt.Errorf("kafka: ca: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, nil, fmt.Errorf("kafka: ca: no certificate in %s", file)
		}
		config.Net.TLS.Config.RootCAs = pool
	}

	return addrs, config, nil
}
