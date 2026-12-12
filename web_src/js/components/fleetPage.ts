let leaving = false;

// goTo leaves the Edit tab for url without the unsaved-changes warning: the change it made is on the server
export function goTo(url: string) {
  leaving = true;
  window.location.assign(url);
}

// guardFleetUnload warns before the tab closes or leaves while dirty says something isn't saved or sent yet
export function guardFleetUnload(dirty: () => boolean) {
  window.addEventListener('beforeunload', (e) => {
    if (!leaving && dirty()) e.preventDefault();
  });
}
