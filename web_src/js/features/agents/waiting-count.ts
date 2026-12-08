// setWaitingCount shows the doer's tasks waiting on them in the repo header's AI tab, hidden at none
export function setWaitingCount(waiting: number | undefined) {
  const label = document.querySelector('#repo-agents-waiting');
  if (!label || waiting === undefined) return;
  label.textContent = waiting < 1000 ? String(waiting) : `${(waiting / 1000).toFixed(1)}k`; // as the template's CountFmt
  label.classList.toggle('tw-hidden', waiting === 0);
}
