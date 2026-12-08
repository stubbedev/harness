package claudesession

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// budgetFixture is a budget on a clock the test moves by hand.
func budgetFixture() (*deliveryBudget, *time.Time) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	budget := newDeliveryBudget()
	budget.now = func() time.Time { return now }
	return budget, &now
}

func TestDeliveryBudgetAllowsABurstThenRefuses(t *testing.T) {
	t.Parallel()
	budget, _ := budgetFixture()

	for i := range burstMessages {
		require.True(t, budget.allow("pid:1"), "message %d of the burst fits", i+1)
	}
	require.False(t, budget.allow("pid:1"), "the message past the burst is dropped")
	require.False(t, budget.allow("pid:1"), "and stays dropped inside the window")
}

func TestDeliveryBudgetResetsAfterAWindow(t *testing.T) {
	t.Parallel()
	budget, now := budgetFixture()

	for range burstMessages {
		require.True(t, budget.allow("pid:1"))
	}
	require.False(t, budget.allow("pid:1"))

	*now = now.Add(burstWindow)
	require.True(t, budget.allow("pid:1"), "a new window carries a fresh budget")
}

func TestDeliveryBudgetIsPerSender(t *testing.T) {
	t.Parallel()
	budget, _ := budgetFixture()

	for range burstMessages {
		require.True(t, budget.allow("pid:1"))
	}
	require.True(t, budget.allow("pid:2"), "one sender's burst does not spend another's budget")
}

func TestDeliveryBudgetForgetsSendersPastTheirWindow(t *testing.T) {
	t.Parallel()
	budget, now := budgetFixture()

	require.True(t, budget.allow("pid:1"))
	*now = now.Add(burstWindow)
	require.True(t, budget.allow("pid:2"))
	require.NotContains(t, budget.senders, "pid:1", "a window that passed leaves no counter behind")
}

func TestDeliveryBudgetBoundsTheConnectionsServedAtOnce(t *testing.T) {
	t.Parallel()
	budget, _ := budgetFixture()

	for range maxInFlight {
		require.True(t, budget.enter())
	}
	require.False(t, budget.enter(), "the inbox serves a bounded number of connections")

	budget.leave()
	require.True(t, budget.enter(), "a finished connection frees its slot")
}

func TestBudgetKeyPrefersTheKernelIdentity(t *testing.T) {
	t.Parallel()
	require.Equal(t, "pid:7", budgetKey(peerIdentity{pid: 7}, true, "uds:/run/x.sock"))
	require.Equal(t, "from:uds:/run/x.sock", budgetKey(peerIdentity{}, false, "uds:/run/x.sock"),
		"a sender the kernel did not name is accounted by what its frame claims")
}

func TestSameUserComparesTheUid(t *testing.T) {
	t.Parallel()
	require.True(t, peerIdentity{uid: os.Getuid()}.sameUser())
	require.False(t, peerIdentity{uid: os.Getuid() + 1}.sameUser())
}

func TestBudgetKeyNamesThePidItReads(t *testing.T) {
	t.Parallel()
	require.Equal(t, "pid:"+strconv.Itoa(os.Getpid()), budgetKey(peerIdentity{pid: os.Getpid()}, true, ""))
}
