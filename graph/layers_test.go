package graph

import "testing"

// A C# test file is a stem suffix at a case boundary (ParcelTest.cs,
// ParcelTests.cs, parcel_tests.cs), never a substring: Contest.cs and Latest.cs
// are production code. Every caller of LayerOf asks the same question.
func TestLayerOfCSharpTestNames(t *testing.T) {
	for path, tests := range map[string]bool{
		"svc/ParcelTest.cs": true, "svc/ParcelTests.cs": true, "svc/parcel_tests.cs": true, "svc/parcel_test.cs": true,
		"svc/Contest.cs": false, "svc/Latest.cs": false, "svc/Contests.cs": false, "svc/Attestation.cs": false,
		"svc/Parcel.cs": false, "svc/contests/Parcel.cs": false,
		"svc/unittests/Parcel.cs": true, "svc/ParcelTests/Parcel.cs": true,
	} {
		if got := LayerOf(path) == LayerTests; got != tests {
			t.Errorf("LayerOf(%s) is the tests layer = %t, want %t", path, got, tests)
		}
		if got := isTestDoubleFile(path); got != tests {
			t.Errorf("isTestDoubleFile(%s) = %t, want %t", path, got, tests)
		}
		if got := isNonRouteSiteFile(path); got != tests {
			t.Errorf("isNonRouteSiteFile(%s) = %t, want %t", path, got, tests)
		}
	}
}
