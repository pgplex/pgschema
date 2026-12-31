// Turns the "Blog" label above a post's title into a link back to the blog index.
function linkBlogBreadcrumb() {
  if (!window.location.pathname.startsWith("/blog/")) return;

  const eyebrow = document.querySelector("#header .eyebrow");
  if (!eyebrow || eyebrow.textContent.trim() !== "Blog" || eyebrow.querySelector("a")) return;

  const link = document.createElement("a");
  link.href = "/blog";
  link.className = "pgschema-blog-breadcrumb";
  link.textContent = "Blog"; // style.css draws the arrow
  eyebrow.replaceChildren(link);
}

// Keeps the heading being read in view when the list of headings is taller than its column.
let shownHeading = null;
function revealCurrentHeading() {
  if (!window.location.pathname.startsWith("/blog/")) return;

  const current = document.querySelector('#table-of-contents .toc-item[data-active-deepest="true"]');
  if (!current || current === shownHeading) return;
  shownHeading = current;

  const list = current.closest('[data-component-part="scroll-area-viewport"]');
  if (!list || !list.clientHeight) return;

  const edge = 56; // clears the faded top and bottom of the list
  const box = list.getBoundingClientRect();
  const item = current.getBoundingClientRect();
  let distance = 0;
  if (item.top < box.top + edge) distance = item.top - (box.top + edge);
  else if (item.bottom > box.bottom - edge) distance = item.bottom - (box.bottom - edge);
  if (!distance) return;

  const reduceMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  list.scrollBy({ top: distance, behavior: reduceMotion ? "auto" : "smooth" });
}

function updateBlogPost() {
  linkBlogBreadcrumb();
  revealCurrentHeading();
}

updateBlogPost();
new MutationObserver(updateBlogPost).observe(document.documentElement, {
  childList: true,
  subtree: true,
  attributes: true,
  attributeFilter: ["data-active-deepest"],
});
