package service

import (
	"crypto/md5"
	"fmt"
)

// testContactIDFor gives the contact of a test fixture an id, the same for the same email, so
// that a journey and the contact it belongs to agree without spelling an id in each test.
func testContactIDFor(email string) string {
	sum := md5.Sum([]byte(email))
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}
