# mx4 = click.funtik.tech: MTA на хосте прокси-домена и прогрев mx3 + mx4

Статус на 2026-12-07: план, ничего на сервере не делалось. Общая инструкция — [new-mta-server.ru.md](new-mta-server.ru.md), здесь только то, чем этот хост отличается, и план прогрева.

## Что известно (снято 07.12.2026 снаружи, без доступа к серверу)

| Что | Значение |
|---|---|
| IP | 176.57.214.169, хостер **Timeweb Cloud** (RU). AAAA нет |
| A `click.funtik.tech` | есть, 176.57.214.169. Это и имя MTA (HELO, PTR), и домен ссылок/пикселя |
| PTR | **нет** |
| `_spf.semena.run` | IP **нет** (там mx1, mx2, mx3) |
| На хосте уже | nginx 1.28 на 80/443, сертификат Let's Encrypt на `click.funtik.tech` до 14.02.2027. Отдаёт пиксель `/t/o/…` (`200 image/gif`), отписку `/u/…`, на `/` — 404. То есть это прокси трекинга из `post-send-plan.ru.md` |
| Порты снаружи | отвечают **все**, даже 3306 и 12345: перед сервером фильтр Timeweb. Внешний скан ничего не говорит, смотреть `ss` на самом сервере |
| SSH `deploy` с ключом `~/sendry-deploy` | **нет** (`Permission denied`) |

## Чего не сломать: прокси кликов и пикселя

| Риск | Что делаем |
|---|---|
| sendry с ACME слушает порт 80 для выпуска сертификата, а 80 занят nginx | `smtp.tls.acme.enabled: false` (как на mx1/mx3). **Не** выполнять `sendry tls renew` и cron из шага 4 общей инструкции. Для исходящей почты сертификат не нужен |
| ufw с `default deny` закроет 80/443, прокси перестанет отвечать | правила `80/tcp` и `443/tcp` добавить **до** `ufw enable`. Если на хосте уже свой firewall (iptables/nftables/docker), ufw не включать, а дописать правила в существующий |
| 8080 или 25 уже кем-то заняты (часто postfix/exim из коробки) | проверить `ss` (шаг 1). Если 8080 занят — `api.listen_addr: ":8081"` и тот же порт в `web.yaml` и firewall. Если на 25 postfix/exim — остановить и выключить только после того, как убедились, что он ничего не шлёт |
| Смена `hostname` | на nginx не влияет, можно |
| Перезапуск панели после правки `web.yaml` | прокси ходит в панель, на несколько секунд клики и пиксель дадут 502. Делать в тихое время, не во время рассылки |
| Один IP у отправителя и у домена ссылок | если IP mx4 попадёт в блок-лист (Spamhaus SBL и др.), часть фильтров начнёт штрафовать письма **со всех** MTA за ссылки на `click.funtik.tech`, потому что они проверяют IP хоста ссылки. Поэтому прогрев mx4 особенно аккуратный. Если будет проблема — прокси или MTA переносится на отдельный IP |

`upgrade.yml` (кнопка Deploy) трогает только пакет `sendry` и сервисы `sendry`/`sendry-web`, nginx не задевает.

## 0. Запросы в Timeweb и DNS (отправить сразу)

1. **Исходящий 25.** В Timeweb Cloud он закрыт по умолчанию, открывается через поддержку («разблокировать порт 25 для отправки почты», обычно просят описать рассылку и подтвердить отписку). Без этого письма будут висеть в очереди.
2. **PTR** `176.57.214.169 → click.funtik.tech` — в панели Timeweb (сервер → Сеть → IP → обратная зона) или через поддержку. Почтовики сверяют PTR с HELO и A-записью: все три должны давать `click.funtik.tech` ↔ 176.57.214.169. A-запись не проксировать через Cloudflare (серое облако), иначе она укажет на IP Cloudflare.
3. **IPv6.** Если у сервера есть глобальный IPv6 (`ip -6 addr show scope global`), либо AAAA + PTR + `ip6:` в SPF, как у mx3, либо отключить IPv6 у сервера в панели Timeweb. Иначе Gmail отклоняет письма.
4. **SPF** (Cloudflare, зона `semena.run`, TXT `_spf.semena.run`) — дописать `ip4:176.57.214.169`:
   ```
   v=spf1 ip4:77.42.38.2 ip4:49.13.12.61 ip6:2a01:4f9:c014:d3a3::1 ip6:2a01:4f8:c013:2c17::1 ip4:162.55.35.18 ip6:2a01:4f8:c016:caed::1 ip4:176.57.214.169 ~all
   ```
5. A-запись уже есть, DKIM менять не нужно.

Проверка с ноутбука:

```
dig +short @1.1.1.1 click.funtik.tech A       # 176.57.214.169
dig +short @1.1.1.1 -x 176.57.214.169         # click.funtik.tech.
dig +short @1.1.1.1 _spf.semena.run TXT
```

## 1. Разведка на сервере (только чтение)

Зайти тем доступом, что дал Timeweb, и прислать вывод:

```
hostname; lsb_release -ds; ip -br addr
sudo ss -ltnp
sudo ufw status verbose; sudo iptables -S | head -40; sudo nft list ruleset 2>/dev/null | head -40
sudo nginx -T 2>/dev/null | grep -nE 'server_name|listen|proxy_pass|ssl_certificate'
dpkg -l | grep -E 'postfix|exim|sendmail|sendry'
systemctl list-timers | grep -iE 'certbot|acme'
nc -vz -w 5 gmail-smtp-in.l.google.com 25
```

Что смотрим: кто слушает 25/587/8080/8088, куда `proxy_pass` (ожидаем панель `sendry.soroka.app`), чем продлевается сертификат nginx (certbot timer), какой firewall, открыт ли исходящий 25.

## 2. Пользователь deploy и пакет

1. Пользователь `deploy` — блок команд из [deploy.ru.md](deploy.ru.md), «Пользователь `deploy` на каждом сервере».
2. Если задан секрет `DEPLOY_KNOWN_HOSTS` — дописать в него `ssh-keyscan click.funtik.tech`, иначе кнопка Deploy упадёт на mx4 и **не выкатит панель** (job панели идёт только после успешного MTA-job).
3. mx4 уже добавлен в `ansible/inventory/prod.yml`. Пока п.1–2 не сделаны, эти изменения в main не мержить: кнопка Deploy сломается по той же причине.
4. Поставить ту же версию, что на остальных (смотреть в панели «Серверы»):
   ```
   cd ansible
   ~/ansible-venv/bin/ansible-playbook -i inventory/prod.yml playbooks/upgrade.yml -l mx4 -e sendry_version=<версия> --private-key ~/sendry-deploy
   ```
5. `sudo hostnamectl set-hostname click.funtik.tech`

## 3. Конфиг

Взять `/etc/sendry/config.yaml` с mx3 (он новее mx1 и уже с `allowed_ips`) и поменять:

| Параметр | Значение |
|---|---|
| `server.hostname`, `smtp.domain` | `click.funtik.tech` |
| `smtp.tls.acme.enabled` | `false` (или секции `tls` нет) |
| `api.api_key` | новый, `openssl rand -hex 32` |
| `api.allowed_ips` | `46.224.65.96`, `2a01:4f8:c013:ddcd::1` (панель) |
| `api.listen_addr` | `:8080`, если порт свободен (шаг 1) |
| `rate_limit.recipient_domains` | лимиты прогрева, см. ниже |

Положить и проверить — как в общей инструкции, шаг 2 (`install -o root -g sendry -m 640`, `sendry config validate`).

## 4. Firewall

Если на хосте ufw (или ничего):

```
sudo ufw allow 22/tcp
sudo ufw allow 80/tcp
sudo ufw allow 443/tcp
sudo ufw allow 25/tcp
sudo ufw allow from 46.224.65.96 to any port 8080 proto tcp
sudo ufw allow from 2a01:4f8:c013:ddcd::1 to any port 8080 proto tcp
sudo ufw --force enable
```

Если в шаге 1 нашёлся другой firewall — не включать ufw, прислать вывод, правила допишем в него. В облачном firewall Timeweb (если включён) открыть 8080 только для панели.

## 5. Запуск и проверка, что прокси жив

```
sudo systemctl enable --now sendry
curl -s http://127.0.0.1:8080/health
```

С ноутбука сразу после запуска (и после firewall):

```
curl -s -o /dev/null -w '%{http_code} %{content_type}\n' https://click.funtik.tech/t/o/test   # 200 image/gif
curl -s -o /dev/null -w '%{http_code}\n' https://click.funtik.tech/                          # 404
```

## 6. Панель

На `sendry.soroka.app` в `/etc/sendry/web.yaml` (в тихое время, см. выше):

```yaml
sendry:
  servers:
    # ... mx1, mx2, mx3 как есть
    - name: "mx4"
      base_url: "http://click.funtik.tech:8080"
      api_key: "<ключ из шага 3>"
      env: "prod"
  multi_send:
    strategy: weighted
    weights:
      mx1: 10
      mx2: 10
      mx3: 0
      mx4: 0
```

Зачем веса: письма через API панели (`/api/v1/send`) идут на все серверы, где раскатан домен. С `round_robin` mx3 и mx4 сразу получили бы по четверти всего потока. С весом 0 сервер в API-отправку не попадает, а рассылки идут на те серверы, которые отмечены в мастере кампании. Серверы, не перечисленные в `weights`, получают вес 1, поэтому mx1 и mx2 указать обязательно.

```
sudo sendry-web config validate -c /etc/sendry/web.yaml
sudo systemctl restart sendry-web
```

В «Серверах» mx4 зелёный. Затем раскатать на mx3 и mx4 домены, с которых пойдут рассылки (Домены → домен → Deploy), и проверить DKIM, как в шаге 7 общей инструкции.

## 7. Тест

С каждого из mx3/mx4: «Тестовое письмо» из панели на свой Gmail, Mail.ru, Яндекс и на mail-tester.com. В заголовках `spf=pass`, `dkim=pass`, `dmarc=pass`; mail-tester ≥ 9, PTR зелёный; `sendry ip check 176.57.214.169` чистый.

## 8. Прогрев mx3 и mx4

Оба IP холодные. Рассылки на прогрев запускаются из мастера кампании: «Ещё настройки → серверы» — отметить **только mx3 и mx4**, «Поровну». Объём регулируется получателями: отдельный сегмент/список самых активных (открывали за последние 30–90 дней), каждый день новая порция.

План на **один** IP в сутки (на двоих — вдвое больше):

| День | Писем на IP | Условие перехода дальше |
|---|---|---|
| 1 | 50 | |
| 2 | 100 | |
| 3 | 200 | |
| 4 | 400 | отказы (bounce) < 2 %, жалобы < 0,1 %, |
| 5 | 700 | нет блоков и временных отказов 4xx |
| 6–7 | 1 000 | от Mail.ru / Gmail / Яндекса |
| 8–14 | +30–50 % в день | |
| 15+ | до рабочего объёма | |

Если пошли 4xx «rate limited» / «try again later» или жалобы — держать объём день-два, не расти. Если 5xx блок — остановить IP, разбираться.

Страховка на самих mx3/mx4 — лимиты по почтовикам в `config.yaml`. Сверх лимита письмо не теряется, а откладывается в очереди до следующего часа (`deferred`). На старт:

```yaml
rate_limit:
  recipient_domains:
    gmail.com:  { messages_per_hour: 50, messages_per_day: 300 }
    mail.ru:    { messages_per_hour: 50, messages_per_day: 300 }
    yandex.ru:  { messages_per_hour: 50, messages_per_day: 300 }
  default_recipient_domain: { messages_per_hour: 200, messages_per_day: 1000 }
```

Поднимать вместе с планом (правка конфига + `systemctl restart sendry`). Почтовики с алиасами (bk.ru, list.ru, inbox.ru = Mail.ru; ya.ru = Яндекс) лимитируются по своему домену отдельно, это нормально для старта.

Мониторинг: Google Postmaster Tools и postmaster.mail.ru для отправляющих доменов, страница задания отправки (типы ошибок), `sendry ip check` по обоим IP раз в день.

Когда прогрев закончен: веса mx3/mx4 в `web.yaml` поднять до уровня mx1/mx2, лимиты `recipient_domains` убрать или поднять до рабочих.
