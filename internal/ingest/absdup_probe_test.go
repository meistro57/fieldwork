package ingest

import (
	"context"
	"os"
	"testing"

	"fieldwork/internal/arxiv"
)

// Calibration probe against arXiv; skipped unless ARXIV_LIVE=1.
func TestAbstractOverlapProbeLive(t *testing.T) {
	if os.Getenv("ARXIV_LIVE") == "" {
		t.Skip()
	}
	ps, err := arxiv.NewClient(nil, nil).FetchByIDs(context.Background(), []string{"2612.02613v1", "2612.02612v1"})
	if err != nil {
		t.Fatal(err)
	}
	marker := map[string][]string{
		"2612.02613v1": {
			"The resource theory of entanglement (ET) and those for fermionic non-Gaussianity, both at fixed particle number (FPNG) and without this restriction (NG), are generally treated as distinct. Here we show that every invertible local operation in ET can be realized as a branch of an FPNG instrument, implying that each entanglement interconvertibility class is contained within an FPNG class. For qubit systems only, this correspondence extends to all free operations, instruments, and states, establishing the hierarchy ET ⊂ FPNG ⊂ NG meaning that all free operations, instruments and states in the resource theory of entanglement can be recovered from that of non-Gaussianity by enforcing fixed-particle, as well as locality and distinguishability.",
			"Introduction—Quantum resource theories (QRTs) characterize quantum states and their transformations relative to a prescribed set of free operations [\\[1](#page-4-1)[–3\\]](#page-4-2). In ET, these are local operations and classical communication (LOCC) [\\[4](#page-4-3)[–6\\]](#page-4-4), which can prepare precisely the convex hull of pure product states. Indeed, the defining feature of ET is its reliance on a partition into distinguishable, locally addressable subsystems, which determines both its free operations and its free states.",
		},
		"2612.02612v1": {
			"Latent entropy (L entropy) was proposed as a genuine multipartite entanglement measure that is monotone under local operations and classical communication (LOCC) on average [Phys. Rev. Lett. 136, 080202 (2026)]. We show that it is not. A deterministic three-qutrit LOCC transformation strictly increases L entropy and each of its bipartite factors. Average-increasing single-party measurements exist also for three, four, and five qubits, so the violations are neither small nor confined to three qubits. We identify the two steps of the published monotonicity proof that fail.",
			"Basak, Malvimat, and Yoon [1] state that latent entropy (L entropy) satisfies all essential properties of a genuine multipartite entanglement measure, including monotonicity under local operations and classical communication (LOCC) on average (their condition 3). This property is what makes a quantity an entanglement measure [3]. We give a deterministic three-qutrit LOCC transformation that strictly increases L entropy and each of its bipartite factors, show that average-increasing measurements exist also for three, four, and five qubits, and identify the failing steps of the proof in Ref. [1].",
		},
	}
	for _, p := range ps {
		for i, para := range marker[p.ID] {
			t.Logf("%s para %d (%s): containment %.2f", p.ID, i, map[int]string{0: "abstract", 1: "body"}[i], AbstractContainment(para, p.Abstract))
		}
	}
}
