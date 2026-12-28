package kafka

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/IBM/sarama"
)

// Topic says how a topic is kept. What is zero is as the cluster has it for every topic.
type Topic struct {
	Name string
	// Partitions is how many readers of a group can share the topic. A key belongs to one of them.
	Partitions int32
	// Replicas is how many brokers have each partition. It is for a new topic only.
	Replicas int16
	// Retention is how long a message is kept, and up to an eighth and some minutes longer. Kafka deletes files of many
	// messages, never single ones, so this sets the age of a file (segment.ms) too: where little is published, a message
	// would stay for another week otherwise.
	Retention time.Duration
	// MaxMessageBytes is the size of the largest message, with its key and its headers.
	MaxMessageBytes int
	// Config has other settings by their names in Kafka, for example "cleanup.policy": "compact".
	Config map[string]string
}

// EnsureTopics makes the topics that are missing, and gives those that are there the settings that topics asks for. It
// can be called by several replicas of a service at the same time, and each time they start. u is the URL of the broker
// ([broker.Broker.URI]).
//
// A topic gets more partitions if it has too few, and never fewer. From then on some keys are in another partition: what
// comes with such a key can be handled before what is still in the old one.
//
// A cluster that makes topics on their first use makes them with its own settings, mostly with one partition. So call it
// before the first message is published or read.
func EnsureTopics(ctx context.Context, u *url.URL, topics ...Topic) error {
	addrs, config, err := Config(u)
	if err != nil {
		return err
	}
	config.Metadata.Full, config.Metadata.AllowAutoTopicCreation = false, false // to look at a topic must not make it
	if !config.Version.IsAtLeast(sarama.V2_4_0_0) {
		config.Version = sarama.V2_4_0_0 // the first that has a default for the number of replicas
	}

	done := make(chan error, 1)
	go func() { done <- ensureAll(addrs, config, topics) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func ensureAll(addrs []string, config *sarama.Config, topics []Topic) error {
	admin, err := sarama.NewClusterAdmin(addrs, config)
	if err != nil {
		return err
	}
	defer func() { _ = admin.Close() }()
	for _, t := range topics {
		if err := t.ensure(admin); err != nil {
			return fmt.Errorf("kafka: topic %s: %w", t.Name, err)
		}
	}
	return nil
}

func (t *Topic) settings() map[string]*string {
	settings := make(map[string]*string, len(t.Config)+3)
	if t.Retention > 0 {
		settings["retention.ms"] = new(strconv.FormatInt(t.Retention.Milliseconds(), 10))
		settings["segment.ms"] = new(strconv.FormatInt(max(t.Retention/8, time.Minute).Milliseconds(), 10))
	}
	if t.MaxMessageBytes > 0 {
		settings["max.message.bytes"] = new(strconv.Itoa(t.MaxMessageBytes))
	}
	for name, value := range t.Config {
		settings[name] = new(value)
	}
	return settings
}

func (t *Topic) ensure(admin sarama.ClusterAdmin) error {
	partitions, err := partitionsOf(admin, t.Name)
	if err != nil {
		return err
	}
	if partitions == 0 {
		detail := &sarama.TopicDetail{NumPartitions: -1, ReplicationFactor: -1, ConfigEntries: t.settings()}
		if t.Partitions > 0 {
			detail.NumPartitions = t.Partitions
		}
		if t.Replicas > 0 {
			detail.ReplicationFactor = t.Replicas
		}
		if err := admin.CreateTopic(t.Name, detail, false); !errors.Is(err, sarama.ErrTopicAlreadyExists) {
			return err
		}
		// Another replica of the service was faster. It is seen a moment later.
		for range 50 {
			if partitions, err = partitionsOf(admin, t.Name); err != nil || partitions > 0 {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err != nil {
			return err
		}
	}

	if t.Partitions > partitions {
		if err := admin.CreatePartitions(t.Name, t.Partitions, nil, false); err != nil {
			if now, errNow := partitionsOf(admin, t.Name); errNow != nil || now < t.Partitions {
				return err
			}
		}
	}
	return t.change(admin)
}

// change sets what is different. Whoever may not change a topic can still use one that is as it should be.
func (t *Topic) change(admin sarama.ClusterAdmin) error {
	settings := t.settings()
	if len(settings) == 0 {
		return nil
	}
	now, err := admin.DescribeConfigs([]*sarama.ConfigResource{{
		Type: sarama.TopicResource, Name: t.Name, ConfigNames: slices.Sorted(maps.Keys(settings)),
	}}, sarama.DescribeConfigsOptions{})
	if err != nil {
		return err
	}
	for _, topic := range now {
		if !errors.Is(topic.ErrorCode, sarama.ErrNoError) {
			return topic.ErrorCode
		}
		for _, entry := range topic.Configs {
			if value, ok := settings[entry.Name]; ok && *value == entry.Value {
				delete(settings, entry.Name)
			}
		}
	}
	if len(settings) == 0 {
		return nil
	}
	changes := make(map[string]sarama.IncrementalAlterConfigsEntry, len(settings))
	for name, value := range settings {
		changes[name] = sarama.IncrementalAlterConfigsEntry{Operation: sarama.IncrementalAlterConfigsOperationSet, Value: value}
	}
	return admin.IncrementalAlterConfig(sarama.TopicResource, t.Name, changes, false)
}

// partitionsOf is 0 for a topic that is not there.
func partitionsOf(admin sarama.ClusterAdmin, name string) (int32, error) {
	topics, err := admin.DescribeTopics([]string{name})
	if err != nil {
		return 0, err
	}
	for _, topic := range topics {
		switch {
		case topic.Name != name:
		case errors.Is(topic.Err, sarama.ErrUnknownTopicOrPartition):
			return 0, nil
		case errors.Is(topic.Err, sarama.ErrNoError):
			return int32(len(topic.Partitions)), nil
		default:
			return 0, topic.Err
		}
	}
	return 0, nil
}
