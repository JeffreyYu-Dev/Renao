import { Window } from "@wailsio/runtime";

function App() {
  return (
    <div>
      <header>
        <span id="title-label" data-wails-drag>
          Title
        </span>
        <button
          type="button"
          onClick={async () => {
            await Window.Minimise();
          }}
        >
          <i className="circular link small inverted grey minus icon"></i>
        </button>
        <button
          type="button"
          onClick={async () => {
            await Window.ToggleFullscreen();
          }}
        >
          <i className="circular link small inverted grey window maximize icon"></i>
        </button>
        <button
          type="button"
          onClick={async () => {
            Window.Close();
          }}
        >
          <i className="circular link small inverted red times icon"></i>
        </button>
      </header>
    </div>
  );
}

export default App;
