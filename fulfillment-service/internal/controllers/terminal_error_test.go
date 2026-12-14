/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package controllers_test

import (
	"errors"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
)

var _ = Describe("TerminalError", func() {
	It("does not pass nil through", func() {
		Expect(controllers.TerminalError(nil)).ToNot(Succeed())
		Expect(controllers.IsTerminal(nil)).To(BeFalse())
	})

	It("marks the error as terminal and keeps the cause reachable", func() {
		cause := errors.New("bad state")
		err := controllers.TerminalError(cause)
		Expect(controllers.IsTerminal(err)).To(BeTrue())
		Expect(errors.Is(err, cause)).To(BeTrue())
		Expect(err).To(MatchError("terminal error: bad state"))
	})

	It("matches through wrapping and joining", func() {
		cause := errors.New("bad state")
		Expect(controllers.IsTerminal(fmt.Errorf("reconcile: %w", controllers.TerminalError(cause)))).To(BeTrue())
		Expect(controllers.IsTerminal(errors.Join(controllers.TerminalError(cause), errors.New("other")))).To(BeTrue())
	})

	It("matches only a terminal target, not one wrapped inside the target", func() {
		// controller-runtime's TerminalError.Is only accepts a direct
		// *TerminalError target; a terminal error wrapped in the target must not
		// match, or errors.Is would report equality for unrelated terminal errors.
		source := controllers.TerminalError(errors.New("bad state"))
		Expect(errors.Is(source, controllers.TerminalError(nil))).To(BeTrue())
		Expect(errors.Is(source, fmt.Errorf("ctx: %w", controllers.TerminalError(errors.New("other"))))).To(BeFalse())
	})

	It("does not mark ordinary errors", func() {
		Expect(controllers.IsTerminal(errors.New("boom"))).To(BeFalse())
		Expect(controllers.IsTerminal(controllers.RequeueAfter(errors.New("boom"), time.Second))).To(BeFalse())
	})

	It("returns the cause of a terminal error", func() {
		cause := errors.New("bad state")
		Expect(controllers.TerminalCause(controllers.TerminalError(cause))).To(BeIdenticalTo(cause))
	})

	It("returns a plain error unchanged", func() {
		plain := errors.New("boom")
		Expect(controllers.TerminalCause(plain)).To(BeIdenticalTo(plain))
	})

	It("returns nil for nil", func() {
		Expect(controllers.TerminalCause(nil)).To(Succeed())
	})
})
