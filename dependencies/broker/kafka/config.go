package kafka

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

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
// Four more are about how much is asked of the brokers, and for how long:
//
//   - acks says who has a message before it counts as published: the leader of its partition (1, the default), every
//     replica that is in step with it (all), or nobody (0).
//   - idempotent=true has the brokers drop a message that the client sent twice because an answer was lost, and keeps the
//     order when something is sent again. It includes acks=all.
//   - maxMessageBytes is the size of the largest message, with its key and its headers (1048576 by default). The topic
//     has a limit of its own, max.message.bytes ([Topic.MaxMessageBytes]), which must not be lower: messages that are
//     sent together are refused together.
//   - timeout=5s is how long a broker may take to answer (30s by default). A consumer group needs a Net.ReadTimeout
//     above its Consumer.Group.Rebalance.Timeout, because a member that joins gets its answer when all have joined; the
//     broker of this package sees to that.
//
// The broker of this package is made with it. A service that needs more than [broker.Broker] has, for example one that
// keeps its position itself, makes a client of its own from the same URL:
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

	if err := demands(config, query); err != nil {
		return nil, nil, err
	}
	return addrs, config, nil
}

// demands reads what a URL asks of the brokers.
func demands(config *sarama.Config, query url.Values) error {
	acks := query.Get("acks")
	switch acks {
	case "":
	case "all":
		config.Producer.RequiredAcks = sarama.WaitForAll
	case "1":
		config.Producer.RequiredAcks = sarama.WaitForLocal
	case "0":
		config.Producer.RequiredAcks = sarama.NoResponse
	default:
		return fmt.Errorf("kafka: acks %q: it is all, 1 or 0", acks)
	}

	if query.Get("idempotent") == "true" {
		if acks != "" && acks != "all" {
			return fmt.Errorf("kafka: idempotent needs acks=all, not %s", acks)
		}
		config.Producer.Idempotent = true
		config.Producer.RequiredAcks = sarama.WaitForAll
		config.Net.MaxOpenRequests = 1
	}

	if size := query.Get("maxMessageBytes"); size != "" {
		n, err := strconv.Atoi(size)
		if err != nil || n <= 0 || n >= int(sarama.MaxRequestSize) {
			return fmt.Errorf("kafka: maxMessageBytes %q: it is a number of bytes below %d", size, sarama.MaxRequestSize)
		}
		config.Producer.MaxMessageBytes = n
		config.Consumer.Fetch.Default = max(config.Consumer.Fetch.Default, int32(n))
	}

	if text := query.Get("timeout"); text != "" {
		d, err := time.ParseDuration(text)
		if err != nil || d <= 0 {
			return fmt.Errorf("kafka: timeout %q: it is a duration such as 5s", text)
		}
		config.Net.DialTimeout, config.Net.ReadTimeout, config.Net.WriteTimeout = d, d, d
		config.Producer.Timeout, config.Admin.Timeout = d, d
	}
	return nil
}
