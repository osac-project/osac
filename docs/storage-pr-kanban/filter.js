/* Filters only the public observations already rendered in this snapshot. */
(() => {
  "use strict";

  const controls = document.getElementById("work-filter");
  const board = document.getElementById("board");
  if (!controls || !board) return;

  const user = document.getElementById("github-user");
  const mode = document.getElementById("work-mode");
  const entries = Array.from(board.querySelectorAll(".pr-card"), (card) => ({
    card,
    author: card.dataset.author.toLowerCase(),
    reviewers: card.dataset.directReviewers.toLowerCase().split(" ").filter(Boolean),
  }));
  const logins = new Set();
  for (const entry of entries) {
    if (entry.author) logins.add(entry.author);
    entry.reviewers.forEach((login) => logins.add(login));
  }
  for (const login of Array.from(logins).sort()) {
    const option = document.createElement("option");
    option.value = login;
    option.textContent = `@${login}`;
    user.append(option);
  }

  const lanes = Array.from(board.querySelectorAll(".lane"), (lane) => ({
    cards: Array.from(lane.querySelectorAll(".pr-card")),
    count: lane.querySelector(".count"),
    empty: lane.querySelector(".empty"),
  }));
  const unknownAuthors = entries.filter(({card}) => card.dataset.authorStatus !== "known").length;
  const unknownRequests = entries.filter(({card}) => card.dataset.reviewStatus === "unavailable").length;
  const partialRequests = entries.filter(({card}) => card.dataset.reviewStatus === "partial").length;
  const cardCount = (count) => `${count} card${count === 1 ? "" : "s"}`;

  function update() {
    const selected = user.value.toLowerCase();
    for (const entry of entries) {
      const authored = entry.author === selected;
      const requested = entry.reviewers.includes(selected);
      const matches = mode.value === "authored" ? authored
        : mode.value === "review" ? requested : authored || requested;
      entry.card.hidden = Boolean(selected) && !matches;
    }
    for (const lane of lanes) {
      const visible = lane.cards.filter((card) => !card.hidden).length;
      lane.count.textContent = visible;
      lane.count.setAttribute("aria-label", `${visible} of ${lane.cards.length} observed cards visible`);
      lane.empty.hidden = visible > 0;
      lane.empty.textContent = selected ? "No known matches in this lane." : lane.empty.dataset.unfiltered;
    }
    const visible = entries.filter(({card}) => !card.hidden).length;
    document.getElementById("visible-card-count").textContent = visible;
    const selection = selected ? `@${selected} · ${mode.selectedOptions[0].textContent}` : "Everyone";
    document.getElementById("filter-summary").textContent =
      `Showing ${visible} of ${entries.length} observed PRs · ${selection}.`;

    const messages = [];
    if (board.dataset.collectionIncomplete === "true") {
      messages.push("Collection is incomplete; additional PRs and user choices may be missing.");
    }
    if ((!selected || mode.value !== "review") && unknownAuthors) {
      messages.push(`Author unavailable on ${cardCount(unknownAuthors)}; author matches and user choices may be missing.`);
    }
    if ((!selected || mode.value !== "authored") && (unknownRequests || partialRequests)) {
      const gaps = [];
      if (unknownRequests) gaps.push(`unavailable on ${cardCount(unknownRequests)}`);
      if (partialRequests) gaps.push(`incomplete on ${cardCount(partialRequests)}`);
      messages.push(`Review requests ${gaps.join("; ")}. Further direct-request matches and user choices may be missing. Known matches remain included; known empty lists are complete.`);
    }
    const coverage = document.getElementById("filter-coverage");
    coverage.textContent = messages.join(" ");
    coverage.hidden = messages.length === 0;
    const empty = document.getElementById("filter-empty");
    empty.textContent = selected
      ? "No observed PRs match this user and mode. Choose Everyone to restore all collected cards."
      : "No PR cards were collected in this snapshot.";
    empty.hidden = visible > 0;
  }

  user.addEventListener("change", update);
  mode.addEventListener("change", update);
  user.value = "";
  mode.value = "both";
  update();
  controls.hidden = false;
})();
