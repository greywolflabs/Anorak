// The count of tasks that need you goes in front of the page's title, `(2) Home - Anorak`. Only this module writes it:
// a page changing its own title goes through pageTitle and setPageTitle, which leave the count where it is.
let shown = '';

export function pageTitle(): string {
  return document.title.startsWith(shown) ? document.title.slice(shown.length) : document.title;
}

export function setPageTitle(title: string) {
  document.title = shown + title;
}

export function setTitleCount(count: number) {
  const title = pageTitle();
  shown = count > 0 ? `(${count > 99 ? '99+' : count}) ` : ''; // as the top bar's count shows it
  setPageTitle(title);
}
