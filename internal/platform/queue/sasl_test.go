package queue

import "testing"

func TestCreateSaslMechanism(t *testing.T) {
	mechanism, err := createSaslMechanism("SCRAM-SHA-512", "user", "password")
	if err != nil {
		t.Fatalf("scram-sha-512: %v", err)
	}
	if mechanism.Name() != "SCRAM-SHA-512" {
		t.Fatalf("scram-sha-512 name: got %s", mechanism.Name())
	}

	_, err = createSaslMechanism("scram-sha-256", "user", "password")
	if err == nil {
		t.Fatal("scram-sha-256 was accepted")
	}
}
