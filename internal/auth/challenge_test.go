package auth

import "testing"

func TestLoginChallengeAllowsFiveAttemptsAndCanBeCompleted(t *testing.T) {
	svc, _ := newTestService(t)
	token, err := svc.NewLoginChallenge(42, "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		userID, err := svc.ConsumeLoginChallenge(token, "127.0.0.1", "test")
		if err != nil || userID != 42 {
			t.Fatalf("attempt %d unexpectedly failed: %d, %v", i+1, userID, err)
		}
	}
	if _, err := svc.ConsumeLoginChallenge(token, "127.0.0.1", "test"); err == nil {
		t.Fatal("sixth attempt should be rejected")
	}

	token, err = svc.NewLoginChallenge(42, "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	svc.CompleteLoginChallenge(token)
	if _, err := svc.ConsumeLoginChallenge(token, "127.0.0.1", "test"); err == nil {
		t.Fatal("completed challenge should be gone")
	}
}
