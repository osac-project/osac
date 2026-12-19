/* Filters only the public observations already rendered in this snapshot. */
(() => {
  "use strict";

  const controls = document.getElementById("work-filter");
  const board = document.getElementById("board");
  if (!controls || !board) return;

  const user = document.getElementById("github-user");
  const mode = document.getElementById("work-mode");
  const choices = document.getElementById("github-user-choices");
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
    const chip = document.createElement("label");
    chip.className = "filter-chip";
    const radio = document.createElement("input");
    radio.type = "radio";
    radio.name = "github-user";
    radio.value = login;
    const label = document.createElement("span");
    label.textContent = `@${login}`;
    chip.append(radio, label);
    choices.append(chip);
  }

  const search = document.getElementById("user-search-query");
  const userRadios = Array.from(choices.querySelectorAll("input"));
  const manyUsers = logins.size > 12;
  document.getElementById("user-search").hidden = !manyUsers;
  user.classList.toggle("many-users", manyUsers);

  function filterChoices() {
    const query = search.value.trim().toLowerCase().replace(/^@/, "");
    let matches = 0;
    for (const radio of userRadios) {
      const matchesSearch = radio.value.includes(query);
      if (radio.value && matchesSearch) matches++;
      radio.labels[0].hidden = Boolean(radio.value) && !radio.checked && !matchesSearch;
    }
    document.getElementById("user-choice-summary").textContent = query
      ? `${matches} of ${logins.size} users match this search.`
      : `${logins.size} users available. Scroll or use arrow keys to browse.`;
  }

  search.addEventListener("input", filterChoices);
  document.getElementById("user-search-clear").addEventListener("click", () => {
    search.value = "";
    filterChoices();
    search.focus();
  });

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
    const selected = user.querySelector("input:checked").value.toLowerCase();
    const selectedMode = mode.querySelector("input:checked");
    for (const entry of entries) {
      const authored = entry.author === selected;
      const requested = entry.reviewers.includes(selected);
      const matches = selectedMode.value === "authored" ? authored
        : selectedMode.value === "review" ? requested : authored || requested;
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
    const selection = selected ? `@${selected} · ${selectedMode.labels[0].textContent}` : "Everyone";
    document.getElementById("filter-summary").textContent =
      `Showing ${visible} of ${entries.length} observed PRs · ${selection}.`;

    const messages = [];
    if (board.dataset.collectionIncomplete === "true") {
      messages.push("Collection is incomplete; additional PRs and user choices may be missing.");
    }
    if ((!selected || selectedMode.value !== "review") && unknownAuthors) {
      messages.push(`Author unavailable on ${cardCount(unknownAuthors)}; author matches and user choices may be missing.`);
    }
    if ((!selected || selectedMode.value !== "authored") && (unknownRequests || partialRequests)) {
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

  choices.addEventListener("change", () => {
    update();
    filterChoices();
  });
  mode.addEventListener("change", update);
  user.querySelector('input[value=""]').checked = true;
  mode.querySelector('input[value="both"]').checked = true;
  search.value = "";
  filterChoices();
  update();
  controls.hidden = false;
})();
