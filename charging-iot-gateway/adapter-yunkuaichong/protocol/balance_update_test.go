package protocol

import "testing"

// TestBuildBalanceUpdateBodyRoundTrip pins the 0x42 layout: pile id (7B BCD),
// gun, 8-byte physical card, balance in fen (LE). The pile reads exactly these
// offsets, so an off-by-one here silently keeps a session at the old ceiling.
func TestBuildBalanceUpdateBodyRoundTrip(t *testing.T) {
	pile := []byte{0x55, 0x03, 0x14, 0x12, 0x78, 0x23, 0x05}
	body := BuildBalanceUpdateBody(pile, 2, []byte("OCT10000"), 123456)

	if len(body) != 20 {
		t.Fatalf("body length = %d, want 20", len(body))
	}
	u, err := ParseBalanceUpdate(body)
	if err != nil {
		t.Fatal(err)
	}
	// v1.6 BCD is high-nibble first: 55 03 14 ... decodes to 55031412782305.
	if u.PileID != "55031412782305" {
		t.Fatalf("pile id = %q", u.PileID)
	}
	if u.GunNo != 2 {
		t.Fatalf("gun = %d", u.GunNo)
	}
	if string(u.PhysicalCard) != "OCT10000" {
		t.Fatalf("card = %q", u.PhysicalCard)
	}
	if u.AmountCents != 123456 {
		t.Fatalf("cents = %d", u.AmountCents)
	}
}

// A short card must be zero padded, not shifted: the pile matches cards by all
// 8 bytes and would reject a 5-byte payload parked at the wrong offset.
func TestBuildBalanceUpdatePadsShortCard(t *testing.T) {
	body := BuildBalanceUpdateBody(nil, 1, []byte("abc"), 1)
	u, err := ParseBalanceUpdate(body)
	if err != nil {
		t.Fatal(err)
	}
	if string(u.PhysicalCard) != "abc\x00\x00\x00\x00\x00" {
		t.Fatalf("card = %q", u.PhysicalCard)
	}
}
