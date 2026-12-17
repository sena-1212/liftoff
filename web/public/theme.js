// 고른 테마를 첫 화면을 그리기 전에 적용해, 새로고침할 때 다른 색이 번쩍이지 않게 한다.
// 모듈이나 묶음에 넣으면 그린 뒤에 실행되고, HTML 안에 쓰면 CSP에 막힌다.
// 저장하는 이름과 적용하는 곳은 src/components/ColorMode.tsx와 같아야 한다.
(() => {
  let mode;
  try {
    mode = localStorage.getItem('liftoff-theme');
  } catch {
    return;
  }
  if (mode !== 'light' && mode !== 'dark') return;
  document.documentElement.dataset.theme = mode;
  document.querySelector('meta[name="color-scheme"]').content = mode;
  for (const meta of document.querySelectorAll('meta[name="theme-color"]')) {
    meta.setAttribute('media', meta.dataset.scheme === mode ? 'all' : 'not all');
  }
})();
