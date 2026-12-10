@echo off
setlocal
cd /d "%~dp0"

where python >nul 2>nul
if errorlevel 1 (
  echo Python не найден в PATH. Установите Python 3.10+ и отметьте "Add Python to PATH".
  exit /b 1
)

python -m venv .venv
if errorlevel 1 exit /b 1
call ".venv\Scripts\python.exe" -m pip install --upgrade pip
call ".venv\Scripts\pip.exe" install -r requirements.txt
if errorlevel 1 exit /b 1

rem Ставим сам пакет, чтобы работало "python -m bypass_tray" без PYTHONPATH.
call ".venv\Scripts\pip.exe" install -e .
if errorlevel 1 (
  echo.
  echo Не удалось установить пакет. Приложение всё равно работает через run.bat.
)

rem issue #2.2: общее ядро bypass-manager (корень монорепо) — приложение
rem делегирует ему генерацию конфига и разбор ссылок (3E); без ядра чистая
rem установка падает на первом подключении. run.bat даёт PYTHONPATH только
rem для src/ этого пакета, поэтому ядро ставится в то же окружение.
call ".venv\Scripts\pip.exe" install -e ..\..
if errorlevel 1 (
  echo.
  echo Не удалось установить общее ядро bypass-manager (корень монорепо) —
  echo конфиг Xray генерироваться не будет (issue #2).
)

echo.
echo Готово. Запуск: run.bat
echo Проверка статусов без трея: ".venv\Scripts\python.exe" -m bypass_tray --status
echo Проверки: ".venv\Scripts\python.exe" tests\smoke_test.py
echo Автозапуск: положите ярлык на run.bat в папку shell:startup (Win+R -^> shell:startup)
endlocal
